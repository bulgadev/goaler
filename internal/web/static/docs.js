{
  const ALLOWED_TAGS = new Set([
    'P', 'DIV', 'BR', 'H1', 'H2', 'H3', 'UL', 'OL', 'LI',
    'BLOCKQUOTE', 'PRE', 'HR', 'B', 'STRONG', 'I', 'EM',
    'U', 'S', 'STRIKE', 'DEL', 'CODE', 'SPAN', 'A', 'MARK',
  ]);
  const DROPPED_TAGS = new Set([
    'SCRIPT', 'STYLE', 'IFRAME', 'OBJECT', 'EMBED', 'SVG',
    'MATH', 'NOSCRIPT', 'TEMPLATE', 'HEAD', 'TITLE',
  ]);
  const COLLAPSE_KEY = 'goaler_collapsed_folders';
  const SPOILER = 'SPAN.spoiler';
  const FIGURE = 'FIGURE.doc-img';
  const images = window.goalerImages;

  let currentDocId = null;
  // Last saved version per note; saves only apply over it (409 otherwise).
  const docVersions = new Map();
  let dirty = false;
  let saveTimer = 0;
  // Saves are single-flight: one PUT at a time, so writes can never land out of
  // order. Each queued job is a snapshot taken when the save was requested, so
  // switching notes while a save is running cannot lose or misroute edits.
  let saveInFlight = null; // Promise of the running drain loop, or null
  let inFlightJob = null; // { data, keepalive } currently being sent
  const saveQueue = []; // pending snapshots, at most one per doc (latest wins)
  const KEEPALIVE_MAX = 60 * 1024; // browsers cap keepalive bodies at 64 KiB total
  let deleteArmTimer = 0;
  let folderDeleteArmTimer = 0;
  let lastRange = null;
  let dragState = null;

  const getApp = () => document.getElementById('docs-app');
  const getTree = () => document.getElementById('doc-tree');
  const getPane = () => document.getElementById('doc-pane');
  const getTitle = () => getPane()?.querySelector('.doc-title') || null;
  const getBody = () => getPane()?.querySelector('.doc-body') || null;
  const getStatus = () => getPane()?.querySelector('.doc-status') || null;
  const getSizeInput = () => getPane()?.querySelector('.tb-size') || null;

  const clampSize = (n) => Math.min(72, Math.max(10, Math.round(n)));

  // ---- folder collapse state ----

  function readCollapsed() {
    try {
      const raw = localStorage.getItem(COLLAPSE_KEY);
      if (!raw) return new Set();
      const arr = JSON.parse(raw);
      return new Set(Array.isArray(arr) ? arr.map(String) : []);
    } catch {
      return new Set();
    }
  }

  function writeCollapsed(set) {
    try {
      localStorage.setItem(COLLAPSE_KEY, JSON.stringify([...set]));
    } catch {}
  }

  function setFolderCollapsed(folderId, collapsed) {
    const id = String(folderId);
    const set = readCollapsed();
    if (collapsed) set.add(id);
    else set.delete(id);
    writeCollapsed(set);
    const branch = document.querySelector(`.folder-branch[data-folder-id="${id}"]`);
    if (branch) {
      branch.classList.toggle('collapsed', collapsed);
      branch.querySelector(':scope > .folder-row .folder-toggle')
        ?.setAttribute('aria-expanded', String(!collapsed));
    }
  }

  function expandFolder(folderId) {
    if (!folderId) return;
    setFolderCollapsed(folderId, false);
  }

  function applyCollapseState() {
    const set = readCollapsed();
    document.querySelectorAll('.folder-branch').forEach((branch) => {
      const collapsed = set.has(branch.dataset.folderId);
      branch.classList.toggle('collapsed', collapsed);
      branch.querySelector(':scope > .folder-row .folder-toggle')
        ?.setAttribute('aria-expanded', String(!collapsed));
    });
  }

  // ---- status & sidebar sync ----

  function setStatus(text, saving = false) {
    const el = getStatus();
    if (!el) return;
    el.textContent = text;
    el.classList.toggle('saving', saving);
  }

  // Phones show either the list of notes or the open note (CSS keys off .show-doc).
  function showDoc(on) {
    getApp()?.classList.toggle('show-doc', on);
  }

  // Phone layout: the list and the open note are separate screens.
  const phone = () => matchMedia('(max-width: 720px)').matches;
  const onList = () => phone() && !getApp()?.classList.contains('show-doc');
  // Set when a note is opened from the phone list; the history entry htmx
  // pushes for it is then tagged so Back knows the list is right behind it.
  let openingFromList = false;

  function cleanHTMLForSave(el) {
    if (!el) return '';
    const html = el.innerHTML.replace(/\u200B/g, '');
    const text = el.textContent.replace(/\u200B/g, '').trim();
    if (!text && !/<(img|hr|ul|ol|li|h1|h2|h3|blockquote|pre)\b/i.test(html)) {
      return '';
    }
    return html;
  }

  function syncSidebarPreview() {
    if (!currentDocId) return;
    const item = document.querySelector(`.doc-item[data-doc-id="${currentDocId}"]`);
    if (!item) return;
    const titleEl = getTitle();
    const bodyEl = getBody();
    const tSpan = item.querySelector('.doc-item-title');
    const pSpan = item.querySelector('.doc-item-preview');

    if (tSpan && titleEl) {
      const val = titleEl.value.trim();
      tSpan.textContent = val || 'Untitled';
      tSpan.classList.toggle('untitled', !val);
    }
    if (pSpan && bodyEl) {
      const plain = previewText(bodyEl);
      pSpan.textContent = plain.length > 72 ? plain.slice(0, 72) + '…' : plain;
    }
  }

  // previewText mirrors the server's PreviewText: block text joined by spaces,
  // each spoiler shown as [...] so the list never gives an answer away.
  const PREVIEW_BREAKS = new Set(['P', 'DIV', 'BR', 'H1', 'H2', 'H3', 'LI', 'BLOCKQUOTE', 'PRE', 'HR']);
  function previewText(root) {
    let out = '';
    const walk = (n) => {
      if (n.nodeType === Node.TEXT_NODE) {
        out += n.textContent;
        return;
      }
      if (n.nodeType !== Node.ELEMENT_NODE) return;
      if (n.matches(SPOILER)) {
        out += '[...]';
        return;
      }
      if (PREVIEW_BREAKS.has(n.tagName)) out += ' ';
      for (const c of n.childNodes) walk(c);
    };
    for (const c of root.childNodes) walk(c);
    out = out.replace(/\u200B/g, '').replace(/\s+/g, ' ').trim();
    return out || (root.querySelector('img') ? '[Image]' : '');
  }

  function payloadForCurrent() {
    if (!currentDocId) return null;
    const titleEl = getTitle();
    const bodyEl = getBody();
    if (!titleEl || !bodyEl) return null;
    return {
      id: currentDocId,
      title: titleEl.value,
      content: cleanHTMLForSave(bodyEl),
    };
  }

  function queueSave(data, keepalive) {
    const i = saveQueue.findIndex((j) => j.data.id === data.id);
    if (i >= 0) saveQueue[i] = { data, keepalive: keepalive || saveQueue[i].keepalive };
    else saveQueue.push({ data, keepalive });
  }

  function dropQueuedSaves(id) {
    for (let i = saveQueue.length - 1; i >= 0; i--) {
      if (saveQueue[i].data.id === id) saveQueue.splice(i, 1);
    }
  }

  async function sendSave(job) {
    const { data } = job;
    if (currentDocId === data.id) setStatus('Saving…', true);
    const fields = { title: data.title, content: data.content };
    if (!data.force && docVersions.has(data.id)) fields.version = docVersions.get(data.id);
    const body = new URLSearchParams(fields).toString();
    // keepalive lets the request outlive the page, but only for small bodies.
    job.keepaliveUsed = job.keepalive && body.length < KEEPALIVE_MAX;
    try {
      const r = await fetch(`/docs/${data.id}`, {
        method: 'PUT',
        keepalive: job.keepaliveUsed,
        headers: { 'HX-Request': 'true', 'Content-Type': 'application/x-www-form-urlencoded;charset=UTF-8' },
        body,
      });
      if (r.status === 401) {
        saveQueue.length = 0;
        location.href = r.headers.get('HX-Redirect') || '/login';
        return;
      }
      if (r.status === 409) return conflict(data);
      if (!r.ok) throw new Error(String(r.status));
      const v = r.headers.get('X-Doc-Version');
      if (v) docVersions.set(data.id, String(Math.max(Number(v), Number(docVersions.get(data.id) ?? 0))));
      const more = saveQueue.some((j) => j.data.id === data.id);
      if (!dirty && !more && currentDocId === data.id) setStatus('Saved', false);
    } catch {
      if (currentDocId === data.id) {
        dirty = true;
        setStatus('Save failed', false);
      }
    }
  }

  // conflict: the note was saved elsewhere since this page loaded it.
  function conflict(data) {
    if (confirm('This note changed somewhere else. Replace it with your version?')) {
      queueSave({ ...data, force: true }, false);
      return;
    }
    saveQueue.length = 0;
    dirty = false;
    location.reload();
  }

  async function drainSaves() {
    while (saveQueue.length) {
      inFlightJob = saveQueue.shift();
      try {
        await sendSave(inFlightJob);
      } finally {
        inFlightJob = null;
      }
    }
  }

  // saveNow snapshots the current note (if dirty) and returns a promise that
  // settles once every queued save has been sent.
  function saveNow(keepalive = false) {
    clearTimeout(saveTimer);
    saveTimer = 0;
    if (dirty) {
      const data = payloadForCurrent();
      if (data) {
        dirty = false;
        queueSave(data, keepalive);
      }
    }
    if (!saveInFlight && saveQueue.length) {
      saveInFlight = drainSaves().finally(() => { saveInFlight = null; });
    }
    return saveInFlight || Promise.resolve();
  }

  // Edits that would be lost if the page went away right now: unsaved input,
  // queued snapshots, or a request that is not allowed to outlive the page.
  const hasUnsafePendingSave = () =>
    dirty || uploads > 0 || saveQueue.length > 0 || (inFlightJob !== null && !inFlightJob.keepaliveUsed);

  function scheduleSave() {
    dirty = true;
    setStatus('Unsaved…', true);
    syncSidebarPreview();
    clearTimeout(saveTimer);
    saveTimer = setTimeout(() => saveNow(false), 500);
  }

  // ---- folder inline create / rename / delete / move ----

  function removeInlineForms() {
    document.querySelectorAll('.folder-inline-form').forEach((el) => el.remove());
  }

  function openNewFolderInput(parentId = '') {
    removeInlineForms();
    const tree = getTree();
    if (!tree) return;

    let container = tree;
    let depth = 0;
    if (parentId) {
      expandFolder(parentId);
      const branch = tree.querySelector(`.folder-branch[data-folder-id="${parentId}"]`);
      const row = branch?.querySelector(':scope > .folder-row');
      const children = branch?.querySelector(':scope > .folder-children');
      if (children) {
        container = children;
        depth = (Number(row?.dataset.depth) || 0) + 1;
      }
    }

    const wrap = document.createElement('div');
    wrap.className = 'folder-inline-form';
    wrap.style.setProperty('--depth', String(depth));

    const input = document.createElement('input');
    input.type = 'text';
    input.className = 'folder-inline-input';
    input.placeholder = parentId ? 'Subfolder name…' : 'Folder name…';
    input.autocomplete = 'off';
    wrap.appendChild(input);

    container.prepend(wrap);
    input.focus();

    let done = false;
    const cancel = () => {
      if (done) return;
      done = true;
      wrap.remove();
    };
    const commit = () => {
      if (done) return;
      const name = input.value.trim();
      done = true;
      wrap.remove();
      if (!name) return;
      const values = { name, active_doc_id: currentDocId || '' };
      if (parentId) values.parent_id = parentId;
      htmx.ajax('POST', '/folders', { target: '#doc-tree', swap: 'outerHTML', values });
    };

    input.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        commit();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        cancel();
      }
    });
    input.addEventListener('blur', commit);
  }

  function openRenameFolderInput(folderId, currentName) {
    removeInlineForms();
    const row = document.querySelector(`.folder-row[data-folder-id="${folderId}"]`);
    const nameEl = row?.querySelector('.folder-name');
    if (!row || !nameEl) return;

    const input = document.createElement('input');
    input.type = 'text';
    input.className = 'folder-inline-input';
    input.value = currentName || nameEl.textContent || '';
    input.autocomplete = 'off';

    row.draggable = false;
    row.classList.add('editing');
    nameEl.replaceWith(input);
    input.focus();
    input.select();

    let done = false;
    const restore = (text) => {
      row.draggable = true;
      row.classList.remove('editing');
      const span = document.createElement('span');
      span.className = 'folder-name';
      span.textContent = text;
      input.replaceWith(span);
    };
    const cancel = () => {
      if (done) return;
      done = true;
      restore(currentName);
    };
    const commit = () => {
      if (done) return;
      done = true;
      const next = input.value.trim();
      if (!next || next === currentName) {
        restore(currentName);
        return;
      }
      restore(next);
      htmx.ajax('PUT', `/folders/${folderId}`, {
        target: '#doc-tree',
        swap: 'outerHTML',
        values: { name: next, active_doc_id: currentDocId || '' },
      });
    };

    input.addEventListener('click', (e) => e.stopPropagation());
    input.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Enter') {
        e.preventDefault();
        commit();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        cancel();
      }
    });
    input.addEventListener('blur', commit);
  }

  // ---- drag & drop ----

  function clearDragVisuals() {
    document.querySelectorAll('.dragging, .drop-target').forEach((el) => {
      el.classList.remove('dragging', 'drop-target');
    });
    getTree()?.classList.remove('is-dragging');
  }

  function isInvalidFolderDrop(targetFolderId) {
    if (!dragState || dragState.type !== 'folder') return false;
    if (String(targetFolderId) === String(dragState.id)) return true;
    const draggedBranch = document.querySelector(`.folder-branch[data-folder-id="${dragState.id}"]`);
    const targetBranch = document.querySelector(`.folder-branch[data-folder-id="${targetFolderId}"]`);
    return Boolean(draggedBranch && targetBranch && draggedBranch.contains(targetBranch));
  }

  function moveDraggedTo(targetFolderId) {
    if (!dragState) return;
    if (targetFolderId) expandFolder(targetFolderId);
    const active = currentDocId || '';
    if (dragState.type === 'doc') {
      htmx.ajax('POST', `/docs/${dragState.id}/move`, {
        target: '#doc-tree',
        swap: 'outerHTML',
        values: { folder_id: targetFolderId || '', active_doc_id: active },
      });
    } else if (dragState.type === 'folder') {
      if (targetFolderId && isInvalidFolderDrop(targetFolderId)) return;
      htmx.ajax('POST', `/folders/${dragState.id}/move`, {
        target: '#doc-tree',
        swap: 'outerHTML',
        values: { parent_id: targetFolderId || '', active_doc_id: active },
      });
    }
  }

  // ---- rich text selection & formatting ----

  function selectionInsideBody() {
    const body = getBody();
    if (!body) return false;
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0) return false;
    return body.contains(sel.anchorNode) && body.contains(sel.focusNode);
  }

  function saveRange() {
    if (!selectionInsideBody()) return;
    const sel = window.getSelection();
    lastRange = sel.getRangeAt(0).cloneRange();
  }

  function restoreRange() {
    const body = getBody();
    if (!body) return false;
    body.focus();
    const sel = window.getSelection();
    if (selectionInsideBody()) return true;
    if (lastRange && body.contains(lastRange.commonAncestorContainer)) {
      sel.removeAllRanges();
      sel.addRange(lastRange);
      return true;
    }
    const r = document.createRange();
    r.selectNodeContents(body);
    r.collapse(false);
    sel.removeAllRanges();
    sel.addRange(r);
    return true;
  }

  function closestInBody(node, selector) {
    const body = getBody();
    if (!body || !node) return null;
    let el = node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
    while (el && el !== body) {
      if (el.matches(selector)) return el;
      el = el.parentElement;
    }
    return null;
  }

  function updateToolbarState() {
    const pane = getPane();
    const body = getBody();
    if (!pane || !body) return;

    const sel = window.getSelection();
    const inBody = selectionInsideBody();
    if (inBody) saveRange();

    for (const btn of pane.querySelectorAll('[data-cmd]')) {
      let active = false;
      if (inBody) {
        try { active = document.queryCommandState(btn.dataset.cmd); } catch {}
      }
      btn.setAttribute('aria-pressed', String(active));
    }

    const anchor = inBody && sel ? sel.anchorNode : null;
    for (const btn of pane.querySelectorAll('[data-block]')) {
      const tag = btn.dataset.block;
      const active = Boolean(anchor && closestInBody(anchor, tag));
      btn.setAttribute('aria-pressed', String(active));
    }

    const codeBtn = pane.querySelector('[data-action="code"]');
    if (codeBtn) {
      codeBtn.setAttribute('aria-pressed', String(Boolean(anchor && closestInBody(anchor, 'CODE'))));
    }
    const spoilerBtn = pane.querySelector('[data-action="spoiler"]');
    if (spoilerBtn) {
      spoilerBtn.setAttribute('aria-pressed', String(Boolean(anchor && closestInBody(anchor, SPOILER))));
    }

    const sizeInput = getSizeInput();
    if (sizeInput && document.activeElement !== sizeInput && anchor) {
      const el = anchor.nodeType === Node.ELEMENT_NODE ? anchor : anchor.parentElement;
      if (el && body.contains(el)) {
        const px = Math.round(parseFloat(getComputedStyle(el).fontSize) || 16);
        sizeInput.value = String(clampSize(px));
      }
    }
  }

  function toggleBlock(tag) {
    if (!restoreRange()) return;
    const sel = window.getSelection();
    const existing = closestInBody(sel?.anchorNode, tag);
    document.execCommand('formatBlock', false, existing ? 'P' : tag);
    updateToolbarState();
    scheduleSave();
  }

  const escapeHTML = (s) => s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
  const escapeAttr = (s) => escapeHTML(s).replace(/"/g, '&quot;');

  function toggleInlineCode() {
    const body = getBody();
    if (!body || !restoreRange()) return;
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0) return;

    const existing = closestInBody(sel.anchorNode, 'CODE');
    if (existing) {
      const r = document.createRange();
      r.selectNode(existing);
      sel.removeAllRanges();
      sel.addRange(r);
      document.execCommand('insertHTML', false, escapeHTML(existing.textContent || ''));
      saveRange();
      updateToolbarState();
      scheduleSave();
      return;
    }

    const range = sel.getRangeAt(0);
    if (range.collapsed) {
      document.execCommand('insertHTML', false, '<code data-code-sel="1">&#8203;</code>');
      const code = body.querySelector('code[data-code-sel="1"]');
      if (code) {
        code.removeAttribute('data-code-sel');
        const nr = document.createRange();
        if (code.firstChild) nr.setStart(code.firstChild, code.firstChild.length || 0);
        else nr.selectNodeContents(code);
        nr.collapse(false);
        sel.removeAllRanges();
        sel.addRange(nr);
      }
    } else {
      const text = range.toString();
      document.execCommand('insertHTML', false, `<code data-code-sel="1">${escapeHTML(text)}</code>`);
      const code = body.querySelector('code[data-code-sel="1"]');
      if (code) {
        code.removeAttribute('data-code-sel');
        const nr = document.createRange();
        nr.selectNodeContents(code);
        sel.removeAllRanges();
        sel.addRange(nr);
      }
    }
    saveRange();
    updateToolbarState();
    scheduleSave();
  }

  function unwrapNestedFontSizes(root) {
    const nested = [...root.querySelectorAll('span[style]')];
    for (const s of nested) {
      s.style.fontSize = '';
      if (!s.getAttribute('style')?.trim()) {
        const parent = s.parentNode;
        while (s.firstChild) parent.insertBefore(s.firstChild, s);
        parent.removeChild(s);
      }
    }
  }

  const BLOCK_SELECTOR = 'P, DIV, H1, H2, H3, LI, BLOCKQUOTE, PRE, FIGURE';

  // wrapInlineRuns wraps the inline content of a cloned selection in spans
  // from makeSpan: all of it when the selection sits inside one block, else
  // the contents of each innermost block plus any bare inline nodes beside
  // them (a span may not wrap a block).
  function wrapInlineRuns(temp, makeSpan) {
    const wrapChildren = (container) => {
      const span = makeSpan();
      while (container.firstChild) span.appendChild(container.firstChild);
      container.appendChild(span);
    };
    const blocks = [...temp.querySelectorAll(BLOCK_SELECTOR)];
    if (blocks.length === 0) {
      wrapChildren(temp);
      return;
    }
    for (const blk of blocks) {
      if (blk.tagName !== 'FIGURE' && !blk.querySelector(BLOCK_SELECTOR)) wrapChildren(blk);
    }
    for (const node of [...temp.childNodes]) {
      const bareText = node.nodeType === Node.TEXT_NODE && node.textContent !== '';
      const bareInline = node.nodeType === Node.ELEMENT_NODE && !node.matches(BLOCK_SELECTOR) && !node.querySelector(BLOCK_SELECTOR);
      if (bareText || bareInline) {
        const span = makeSpan();
        node.replaceWith(span);
        span.appendChild(node);
      }
    }
  }

  function applyFontSize(rawPx) {
    const px = clampSize(Number(rawPx) || 16);
    const sizeInput = getSizeInput();
    if (sizeInput) sizeInput.value = String(px);

    const body = getBody();
    if (!body || !restoreRange()) return;
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0) return;
    let range = sel.getRangeAt(0);

    // Always mutate via execCommand('insertHTML') so native Ctrl+Z / Ctrl+Y undo works.
    if (range.collapsed) {
      const existingSpan = closestInBody(range.startContainer, 'SPAN[style*="font-size"]');
      if (existingSpan && existingSpan.textContent === '\u200B') {
        const r = document.createRange();
        r.selectNode(existingSpan);
        sel.removeAllRanges();
        sel.addRange(r);
      }
      document.execCommand('insertHTML', false, `<span data-fs-sel="1" style="font-size:${px}px">&#8203;</span>`);
      const span = body.querySelector('span[data-fs-sel="1"]');
      if (span) {
        span.removeAttribute('data-fs-sel');
        const nr = document.createRange();
        if (span.firstChild) nr.setStart(span.firstChild, span.firstChild.length || 0);
        else nr.selectNodeContents(span);
        nr.collapse(false);
        sel.removeAllRanges();
        sel.addRange(nr);
      }
      saveRange();
      updateToolbarState();
      return;
    }

    // If selection covers an entire font-size span, replace the outer span instead of nesting.
    const wrapSpan = closestInBody(range.commonAncestorContainer, 'SPAN[style*="font-size"]');
    if (wrapSpan && wrapSpan.textContent.replace(/\u200B/g, '') === range.toString().replace(/\u200B/g, '')) {
      const r = document.createRange();
      r.selectNode(wrapSpan);
      sel.removeAllRanges();
      sel.addRange(r);
      range = sel.getRangeAt(0);
    }

    const temp = document.createElement('div');
    temp.appendChild(range.cloneContents());
    unwrapNestedFontSizes(temp);
    wrapInlineRuns(temp, () => {
      const span = document.createElement('span');
      span.dataset.fsSel = '1';
      span.style.fontSize = `${px}px`;
      return span;
    });

    document.execCommand('insertHTML', false, temp.innerHTML);
    const spans = [...body.querySelectorAll('span[data-fs-sel="1"]')];
    for (const s of spans) s.removeAttribute('data-fs-sel');
    if (spans.length > 0) {
      const nr = document.createRange();
      nr.setStartBefore(spans[0]);
      nr.setEndAfter(spans[spans.length - 1]);
      sel.removeAllRanges();
      sel.addRange(nr);
    }
    saveRange();
    updateToolbarState();
    scheduleSave();
  }

  // ---- spoilers ----
  // A <span class="spoiler"> hides its text until it is clicked or the caret
  // moves into it; a plain click on a shown spoiler hides it again, and Esc
  // hides them all. data-shown is view state only: the server drops it on
  // save, so a note always opens with its spoilers hidden.
  let spoilerDown = null; // { el, wasShown, x, y } from the last pointerdown

  const isShown = (el) => el.hasAttribute('data-shown');
  function setShown(el, on) {
    if (on) el.setAttribute('data-shown', '');
    else el.removeAttribute('data-shown');
  }

  // The caret strictly inside a spoiler shows it. Sitting at either edge does
  // not, so clicking just past a hidden answer leaves it hidden.
  function showSpoilerAtCaret() {
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0 || !sel.isCollapsed || !selectionInsideBody()) return;
    const sp = closestInBody(sel.anchorNode, SPOILER);
    if (!sp || isShown(sp)) return;
    const before = document.createRange();
    before.selectNodeContents(sp);
    before.setEnd(sel.anchorNode, sel.anchorOffset);
    const at = before.toString().replace(/\u200B/g, '').length;
    const len = sp.textContent.replace(/\u200B/g, '').length;
    if (at > 0 && at < len) setShown(sp, true);
  }

  function hideAllSpoilers() {
    const body = getBody();
    if (!body) return false;
    const shown = body.querySelectorAll(`${SPOILER}[data-shown]`);
    shown.forEach((sp) => setShown(sp, false));
    return shown.length > 0;
  }

  function onSpoilerPointerDown(e) {
    const sp = e.target.closest?.(SPOILER);
    spoilerDown = sp && getBody()?.contains(sp)
      ? { el: sp, wasShown: isShown(sp), x: e.clientX, y: e.clientY }
      : null;
  }

  function onSpoilerClick(e) {
    const down = spoilerDown;
    spoilerDown = null;
    const sp = e.target.closest?.(SPOILER);
    if (!down || sp !== down.el) return;
    if (!down.wasShown) {
      setShown(sp, true);
      return;
    }
    // A drag (selecting text to edit it) is not a hide.
    const sel = window.getSelection();
    const moved = Math.abs(e.clientX - down.x) > 4 || Math.abs(e.clientY - down.y) > 4;
    if (moved || (sel && !sel.isCollapsed)) return;
    setShown(sp, false);
    // Leave no caret behind in hidden text, where typing would vanish.
    sel?.removeAllRanges();
    lastRange = null;
    updateToolbarState();
  }

  // wrapRangeInSpoilers wraps every run of inline nodes the range fully covers
  // in its own spoiler span, one or more per block, and returns the spans.
  function wrapRangeInSpoilers(range) {
    let sc = range.startContainer, so = range.startOffset;
    let ec = range.endContainer, eo = range.endOffset;
    if (ec.nodeType === Node.TEXT_NODE && eo < ec.length) ec.splitText(eo);
    if (sc.nodeType === Node.TEXT_NODE && so > 0) {
      const tail = sc.splitText(so);
      if (ec === sc) ec = tail;
      sc = tail;
      so = 0;
    }
    const r = document.createRange();
    if (sc.nodeType === Node.TEXT_NODE) r.setStartBefore(sc); else r.setStart(sc, so);
    if (ec.nodeType === Node.TEXT_NODE) r.setEndAfter(ec); else r.setEnd(ec, eo);

    const inside = (n) => {
      const nr = document.createRange();
      nr.selectNode(n);
      return r.compareBoundaryPoints(Range.START_TO_START, nr) <= 0 && r.compareBoundaryPoints(Range.END_TO_END, nr) >= 0;
    };
    const isInline = (n) => n.nodeType === Node.TEXT_NODE
      || (n.nodeType === Node.ELEMENT_NODE && !n.matches(BLOCK_SELECTOR) && !n.querySelector(BLOCK_SELECTOR) && n.tagName !== 'BR' && !n.closest('figure'));
    const picked = [];
    const walker = document.createTreeWalker(r.commonAncestorContainer.nodeType === Node.TEXT_NODE ? r.commonAncestorContainer.parentNode : r.commonAncestorContainer, NodeFilter.SHOW_ALL);
    for (let n = walker.currentNode; n; n = walker.nextNode()) {
      if (!r.intersectsNode(n) || !isInline(n) || !inside(n)) continue;
      const parent = n.parentNode;
      if (parent && isInline(parent) && inside(parent)) continue; // its parent is picked
      picked.push(n);
    }
    // Group neighbouring siblings into runs; whitespace-only runs between
    // blocks are not content.
    const runs = [];
    for (const n of picked) {
      const run = runs[runs.length - 1];
      if (run && run[run.length - 1].nextSibling === n) run.push(n);
      else runs.push([n]);
    }
    const spans = [];
    for (const run of runs) {
      if (!run.some((n) => n.textContent.replace(/\u200B/g, '').trim() !== '')) continue;
      for (const n of run) {
        if (n.nodeType === Node.ELEMENT_NODE) n.querySelectorAll(SPOILER).forEach((x) => x.replaceWith(...x.childNodes));
      }
      const span = document.createElement('span');
      span.className = 'spoiler';
      run[0].before(span);
      span.append(...run.map((n) => (n.nodeType === Node.ELEMENT_NODE && n.matches(SPOILER) ? [...n.childNodes] : [n])).flat());
      run.forEach((n) => { if (n.nodeType === Node.ELEMENT_NODE && n.matches(SPOILER)) n.remove(); });
      spans.push(span);
    }
    return spans;
  }

  // Reviewing on a phone: a tap on a spoiler while the note isn't being edited
  // flips it without focusing the editor, so the keyboard stays down.
  let spoilerTouch = null; // { x, y } of the touch that began on a spoiler
  function onSpoilerTouchStart(e) {
    const t = e.touches[0];
    spoilerTouch = e.touches.length === 1 && e.target.closest?.(SPOILER) ? { x: t.clientX, y: t.clientY } : null;
  }
  function onSpoilerTouchEnd(e) {
    const start = spoilerTouch;
    spoilerTouch = null;
    const body = getBody();
    const sp = e.target.closest?.(SPOILER);
    if (!start || !sp || !body || document.activeElement === body) return;
    const t = e.changedTouches[0];
    if (Math.abs(t.clientX - start.x) > 10 || Math.abs(t.clientY - start.y) > 10) return; // a scroll
    e.preventDefault();
    spoilerDown = null;
    setShown(sp, !isShown(sp));
  }

  // toggleSpoiler unwraps the spoiler around the selection, or wraps the
  // selection in one. With no selection it starts an empty spoiler to type in.
  function toggleSpoiler() {
    const body = getBody();
    if (!body || !restoreRange()) return;
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0) return;
    let range = sel.getRangeAt(0);

    const existing = closestInBody(range.startContainer, SPOILER) || closestInBody(range.endContainer, SPOILER);
    if (existing) {
      // Unwrapped in the DOM: Chrome's insertHTML over a whole span refills
      // the span instead of replacing it.
      const kids = [...existing.childNodes];
      existing.replaceWith(...kids);
      if (kids.length > 0) {
        const r = document.createRange();
        r.setStartBefore(kids[0]);
        r.setEndAfter(kids[kids.length - 1]);
        sel.removeAllRanges();
        sel.addRange(r);
      }
      saveRange();
      updateToolbarState();
      scheduleSave();
      return;
    }

    if (range.collapsed) {
      document.execCommand('insertHTML', false, '<span class="spoiler" data-shown="" data-sp-sel="1">&#8203;</span>');
      const sp = body.querySelector('span[data-sp-sel="1"]');
      if (sp) {
        sp.removeAttribute('data-sp-sel');
        const nr = document.createRange();
        nr.selectNodeContents(sp);
        nr.collapse(false);
        sel.removeAllRanges();
        sel.addRange(nr);
      }
      saveRange();
      updateToolbarState();
      return;
    }

    let spans;
    if (closestInBody(range.startContainer, BLOCK_SELECTOR) === closestInBody(range.endContainer, BLOCK_SELECTOR)) {
      // Inside one block insertHTML keeps the class and native undo.
      const temp = document.createElement('div');
      temp.appendChild(range.cloneContents());
      for (const inner of [...temp.querySelectorAll(SPOILER)]) inner.replaceWith(...inner.childNodes);
      wrapInlineRuns(temp, () => {
        const span = document.createElement('span');
        span.className = 'spoiler';
        span.dataset.spSel = '1';
        return span;
      });
      document.execCommand('insertHTML', false, temp.innerHTML);
      spans = [...body.querySelectorAll('span[data-sp-sel="1"]')];
      for (const sp of spans) sp.removeAttribute('data-sp-sel');
    } else {
      // Across blocks Chrome's insertHTML swaps the class for inline styles,
      // so wrap each block's share of the selection in the DOM instead.
      spans = wrapRangeInSpoilers(range);
    }
    const last = spans[spans.length - 1];
    if (last) {
      // Park the caret just past the new spoiler, outside it, so it hides
      // at once and further typing stays visible.
      let after = last.nextSibling;
      if (!after || after.nodeType !== Node.TEXT_NODE) {
        after = document.createTextNode('\u200B');
        last.after(after);
      }
      const nr = document.createRange();
      nr.setStart(after, after.textContent.startsWith('\u200B') ? 1 : 0);
      nr.collapse(true);
      sel.removeAllRanges();
      sel.addRange(nr);
    }
    saveRange();
    updateToolbarState();
    scheduleSave();
  }

  function sanitizeNode(node, doc) {
    if (node.nodeType === Node.TEXT_NODE) {
      return doc.createTextNode(node.textContent);
    }
    if (node.nodeType !== Node.ELEMENT_NODE) return null;
    const tag = node.tagName.toUpperCase();
    if (DROPPED_TAGS.has(tag)) return null;
    if (tag === 'IMG') {
      // Only images already uploaded here; the server drops any other.
      const id = images.idFrom(node.getAttribute('src') || '');
      return id ? imageFigure({ id, alt: node.alt, width: node.getAttribute('width'), height: node.getAttribute('height') }) : null;
    }

    if (!ALLOWED_TAGS.has(tag)) {
      const frag = doc.createDocumentFragment();
      for (const c of node.childNodes) {
        const sc = sanitizeNode(c, doc);
        if (sc) frag.appendChild(sc);
      }
      return frag;
    }

    const out = doc.createElement(tag.toLowerCase());
    if (tag === 'SPAN' && node.classList.contains('spoiler')) out.className = 'spoiler';
    if (tag === 'SPAN' && node.style?.fontSize) {
      const m = /^(\d{1,3})(?:\.\d+)?px$/i.exec(node.style.fontSize.trim());
      if (m) out.style.fontSize = `${clampSize(Number(m[1]))}px`;
    } else if (tag === 'A') {
      const href = (node.getAttribute('href') || '').trim();
      if (/^(https?:|mailto:)/i.test(href)) {
        out.setAttribute('href', href);
        out.setAttribute('target', '_blank');
        out.setAttribute('rel', 'noopener noreferrer');
      }
    }
    for (const c of node.childNodes) {
      const sc = sanitizeNode(c, doc);
      if (sc) out.appendChild(sc);
    }
    return out;
  }

  // ---- images ----
  // An image is a <figure contenteditable="false"> between paragraphs. A click
  // selects it (then Backspace, Delete or typing replace it, with native
  // undo), a click on a selected one opens it full size.
  let uploads = 0;
  let closedDocAdds = Promise.resolve(); // one at a time, each on top of the last

  function imageFigure({ id, src, alt, width, height }) {
    const fig = document.createElement('figure');
    fig.className = 'doc-img';
    fig.contentEditable = 'false';
    const img = document.createElement('img');
    fig.append(img);
    setFigureImage(fig, { id, src, width, height });
    img.alt = alt || '';
    return fig;
  }

  function setFigureImage(fig, { id, src, width, height }) {
    const img = fig.querySelector('img');
    if (id) fig.dataset.imageId = id;
    img.setAttribute('src', id ? `/images/${id}` : src);
    if (width > 0 && height > 0) {
      img.setAttribute('width', width);
      img.setAttribute('height', height);
    }
  }

  // tidyImages prepares images the browser or the server put into the editor:
  // atomic blocks, with the relative URLs the server accepts.
  function tidyImages() {
    for (const img of getBody()?.querySelectorAll('img') || []) {
      const id = images.idFrom(img.getAttribute('src') || '');
      if (id && img.getAttribute('src') !== `/images/${id}`) img.setAttribute('src', `/images/${id}`);
      const fig = img.closest(FIGURE);
      if (fig) fig.contentEditable = 'false';
      else if (id) img.replaceWith(imageFigure({ id, alt: img.alt, width: img.getAttribute('width'), height: img.getAttribute('height') }));
    }
  }

  function selectedFigure() {
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0 || !selectionInsideBody()) return null;
    const r = sel.getRangeAt(0);
    if (r.startContainer !== r.endContainer || r.endOffset !== r.startOffset + 1) return null;
    const n = r.startContainer.childNodes[r.startOffset];
    return n?.nodeType === Node.ELEMENT_NODE && n.matches(FIGURE) ? n : null;
  }

  function selectFigure(fig) {
    getBody()?.focus({ preventScroll: true });
    const r = document.createRange();
    r.selectNode(fig);
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(r);
    markSelectedFigure();
  }

  function markSelectedFigure() {
    const cur = selectedFigure();
    getBody()?.querySelectorAll(`${FIGURE}.selected`).forEach((f) => { if (f !== cur) f.classList.remove('selected'); });
    cur?.classList.add('selected');
  }

  function onFigureClick(e) {
    const fig = e.target.closest?.(FIGURE);
    if (!fig || !getBody()?.contains(fig)) return;
    if (fig.dataset.wasSelected) {
      const img = fig.querySelector('img');
      images.zoom(img.src, img.alt);
    } else {
      selectFigure(fig);
    }
  }

  // The press itself moves the selection, so note what it was before.
  function onFigurePointerDown(e) {
    const fig = e.target.closest?.(FIGURE);
    if (!fig) return;
    if (selectedFigure() === fig) fig.dataset.wasSelected = '1';
    else delete fig.dataset.wasSelected;
  }

  // The block of the caret when it sits at that block's very start or end.
  function blockAtEdge(atStart) {
    const body = getBody();
    const sel = window.getSelection();
    if (!body || !sel?.isCollapsed || !selectionInsideBody()) return null;
    let block = sel.anchorNode;
    while (block && block.parentNode !== body) block = block.parentNode;
    if (!block) return null;
    const rest = document.createRange();
    rest.selectNodeContents(block);
    if (atStart) rest.setEnd(sel.anchorNode, sel.anchorOffset);
    else rest.setStart(sel.anchorNode, sel.anchorOffset);
    return rest.toString().replace(/\u200B/g, '') === '' && !rest.cloneContents().querySelector?.('img, hr') ? block : null;
  }

  // handleFigureKey deals with keys next to or on an image; true when done.
  function handleFigureKey(e) {
    const fig = selectedFigure();
    if (fig) {
      if (e.key === 'Backspace' || e.key === 'Delete') {
        e.preventDefault();
        // Leaves an empty line to type on, in one undo step.
        document.execCommand('insertHTML', false, '<p><br></p>');
        updateToolbarState();
        scheduleSave();
        return true;
      }
      if (e.key === 'Enter') {
        e.preventDefault();
        const p = document.createElement('p');
        p.innerHTML = '<br>';
        fig.after(p);
        window.getSelection().collapse(p, 0);
        scheduleSave();
        return true;
      }
      return false;
    }
    if (e.key !== 'Backspace' && e.key !== 'Delete') return false;
    const back = e.key === 'Backspace';
    const block = blockAtEdge(back);
    const next = back ? block?.previousElementSibling : block?.nextElementSibling;
    if (!next?.matches(FIGURE)) return false;
    e.preventDefault();
    selectFigure(next);
    return true;
  }

  // insertImages shows the files right away and swaps in the uploaded ones as
  // they finish. Unfinished ones are not part of a save.
  function insertImages(files) {
    const body = getBody();
    if (!body || !files.length || !restoreRange()) return;
    const sel = window.getSelection();
    const fig = selectedFigure();
    if (fig) sel.setPosition(fig.parentNode, [...fig.parentNode.childNodes].indexOf(fig) + 1);
    else if (!sel.isCollapsed) sel.collapseToEnd();
    const jobs = files.map((file) => ({ file, src: URL.createObjectURL(file) }));
    const holder = document.createElement('div');
    for (const j of jobs) {
      const f = imageFigure({ src: j.src });
      f.classList.add('uploading');
      holder.append(f);
    }
    document.execCommand('insertHTML', false, `${holder.innerHTML}<p data-md-caret="1"><br></p>`);
    const p = body.querySelector('p[data-md-caret="1"]');
    if (p) {
      p.removeAttribute('data-md-caret');
      sel.collapse(p, 0);
    }
    saveRange();
    for (const j of jobs) {
      const el = body.querySelector(`img[src="${j.src}"]`)?.closest(FIGURE);
      if (el) el.contentEditable = 'false';
      uploadInto(el, body, currentDocId, j);
    }
  }

  async function uploadInto(fig, body, docId, { file, src }) {
    uploads++;
    try {
      const up = await images.upload(file);
      if (!fig) return;
      // Changed in place, so undo and redo bring back the uploaded image.
      setFigureImage(fig, up);
      fig.classList.remove('uploading');
      if (body.isConnected) scheduleSave();
      else await (closedDocAdds = closedDocAdds.then(() => addToClosedDoc(docId, up)));
    } catch (err) {
      fig?.remove();
      if (body.isConnected) flashStatus(err.message);
    } finally {
      uploads--;
      setTimeout(() => URL.revokeObjectURL(src), 10000);
    }
  }

  // addToClosedDoc saves an image whose note was left during the upload. The
  // note may have changed since, so it goes at the end of the latest version.
  async function addToClosedDoc(docId, up) {
    if (docId === currentDocId) {
      getBody()?.append(imageFigure(up));
      scheduleSave();
      return;
    }
    await saveNow(false);
    const r = await fetch(`/docs/${docId}/editor`, { headers: { 'HX-Request': 'true' } }).catch(() => null);
    if (!r?.ok) return; // deleted meanwhile, or offline
    const pane = new DOMParser().parseFromString(await r.text(), 'text/html');
    const content = pane.querySelector('.doc-body');
    content.append(imageFigure(up));
    docVersions.set(docId, pane.querySelector('#doc-pane').dataset.docVersion);
    queueSave({ id: docId, title: pane.querySelector('.doc-title').getAttribute('value') || '', content: cleanHTMLForSave(content) }, false);
    await saveNow(false);
  }

  function onImageDrag(e) {
    if (dragState || !images.hasFiles(e.dataTransfer)) return;
    e.preventDefault();
    const body = getBody();
    body.classList.toggle('drop-images', e.type === 'dragover');
    if (e.type !== 'drop') return;
    const r = document.caretRangeFromPoint?.(e.clientX, e.clientY);
    if (r && body.contains(r.startContainer)) {
      const sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(r);
      saveRange();
    }
    insertImages(images.files(e.dataTransfer));
  }

  function handlePaste(e) {
    e.preventDefault();
    const html = e.clipboardData?.getData('text/html');
    const text = e.clipboardData?.getData('text/plain') || '';
    const pasted = images.files(e.clipboardData);
    if (pasted.length && !text) {
      // A copied picture. One of our own (its HTML says so) needs no upload.
      const src = html && new DOMParser().parseFromString(html, 'text/html').querySelector('img')?.getAttribute('src');
      if (!src || !images.idFrom(src)) {
        insertImages(pasted);
        return;
      }
    }
    if (html) {
      const parsed = new DOMParser().parseFromString(html, 'text/html');
      const wrap = document.createElement('div');
      for (const c of parsed.body.childNodes) {
        const sc = sanitizeNode(c, document);
        if (sc) wrap.appendChild(sc);
      }
      if (wrap.innerHTML.trim()) {
        document.execCommand('insertHTML', false, wrap.innerHTML);
        scheduleSave();
        return;
      }
    }
    document.execCommand('insertText', false, text);
    scheduleSave();
  }

  function flashStatus(msg) {
    setStatus(msg, false);
    const id = currentDocId;
    setTimeout(() => {
      if (!dirty && currentDocId === id) setStatus('Saved', false);
    }, 2000);
  }

  function filenameFromDisposition(header, fallback) {
    if (!header) return fallback;
    const m = /filename="([^"]+)"/i.exec(header) || /filename=([^;\s]+)/i.exec(header);
    return m ? m[1] : fallback;
  }

  async function copyMarkdown(url) {
    await saveNow(false);
    try {
      const r = await fetch(url, { headers: { 'HX-Request': 'true' } });
      if (r.status === 401) { location.href = r.headers.get('HX-Redirect') || '/login'; return; }
      if (!r.ok) throw new Error(String(r.status));
      const md = await r.text();
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(md);
      } else {
        const ta = document.createElement('textarea');
        ta.value = md;
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        document.execCommand('copy');
        ta.remove();
      }
      flashStatus('Copied MD');
    } catch {
      flashStatus('Copy failed');
    }
  }

  async function exportMarkdown(url, fallbackName) {
    await saveNow(false);
    const native = document.body.dataset.nativeExport === 'true';
    try {
      if (native) {
        const r = await fetch(url, { method: 'POST', headers: { 'HX-Request': 'true' } });
        if (r.status === 401) { location.href = r.headers.get('HX-Redirect') || '/login'; return; }
        if (!r.ok) throw new Error(String(r.status));
        if (r.headers.get('X-Export-Status') === 'saved') flashStatus('Exported .md');
        return;
      }
      const r = await fetch(url, { headers: { 'HX-Request': 'true' } });
      if (r.status === 401) { location.href = r.headers.get('HX-Redirect') || '/login'; return; }
      if (!r.ok) throw new Error(String(r.status));
      const blob = await r.blob();
      const name = filenameFromDisposition(r.headers.get('Content-Disposition'), fallbackName || 'untitled.md');
      const a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      a.download = name;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(a.href), 1000);
      flashStatus('Exported .md');
    } catch {
      flashStatus('Export failed');
    }
  }

  function tryInlineMarkdown(e) {
    if (e.inputType && e.inputType !== 'insertText') return false;
    const body = getBody();
    const sel = window.getSelection();
    if (!body || !sel || !sel.isCollapsed || sel.rangeCount === 0) return false;
    const range = sel.getRangeAt(0);
    if (range.startContainer.nodeType !== Node.TEXT_NODE) return false;
    const textNode = range.startContainer;
    if (!body.contains(textNode) || closestInBody(textNode, 'CODE, PRE, A')) return false;

    const caret = range.startOffset;
    const raw = textNode.textContent.slice(0, caret);
    let match = null;
    let html = '';

    if ((match = /\[([^\[\]\n]+)\]\((https?:\/\/[^\s()]+|mailto:[^\s()]+)\)$/.exec(raw))) {
      html = `<a href="${escapeAttr(match[2])}" target="_blank" rel="noopener noreferrer">${escapeHTML(match[1])}</a>&#8203;`;
    } else if ((match = /`([^`\n]+)`$/.exec(raw))) {
      html = `<code>${escapeHTML(match[1])}</code>&#8203;`;
    } else if ((match = /\*\*([^*\n]+)\*\*$/.exec(raw)) && match[1].trim() !== '' && (match.index === 0 || raw[match.index - 1] !== '*')) {
      html = `<b>${escapeHTML(match[1])}</b>&#8203;`;
    } else if ((match = /\|\|([^|\n]+)\|\|$/.exec(raw)) && match[1].trim() !== '' && !closestInBody(textNode, SPOILER)) {
      html = `<span class="spoiler">${escapeHTML(match[1])}</span>&#8203;`;
    } else if ((match = /~~([^~\n]+)~~$/.exec(raw)) && match[1].trim() !== '') {
      html = `<s>${escapeHTML(match[1])}</s>&#8203;`;
    } else if ((match = /\*([^*\s](?:[^*\n]*[^*\s])?)\*$/.exec(raw)) && (match.index === 0 || raw[match.index - 1] !== '*')) {
      html = `<i>${escapeHTML(match[1])}</i>&#8203;`;
    }
    if (!match) return false;

    const r = document.createRange();
    r.setStart(textNode, match.index);
    r.setEnd(textNode, caret);
    sel.removeAllRanges();
    sel.addRange(r);
    document.execCommand('insertHTML', false, html);
    return true;
  }

  function tryMarkdownShortcut(e) {
    const isSpace = e.key === ' ';
    const isEnter = e.key === 'Enter';
    if ((!isSpace && !isEnter) || e.ctrlKey || e.metaKey || e.altKey) return false;
    const sel = window.getSelection();
    if (!sel || !sel.isCollapsed || sel.rangeCount === 0) return false;
    const range = sel.getRangeAt(0);
    if (range.startContainer.nodeType !== Node.TEXT_NODE) return false;
    const textNode = range.startContainer;
    const before = textNode.textContent.slice(0, range.startOffset).replace(/\u200B/g, '');
    const body = getBody();

    let prev = textNode.previousSibling;
    while (prev && prev.nodeType === Node.TEXT_NODE && prev.textContent.replace(/\u200B/g, '') === '') {
      prev = prev.previousSibling;
    }
    if (prev && prev.nodeName !== 'BR') return false;
    if (closestInBody(textNode, 'LI, PRE, CODE')) return false;
    if (!body.contains(textNode)) return false;

    // Block shortcuts triggered on Space or Enter: --- (divider) and ``` (code block).
    if (before === '---' || before === '```') {
      e.preventDefault();
      const del = document.createRange();
      del.setStart(textNode, 0);
      del.setEnd(textNode, range.startOffset);
      sel.removeAllRanges();
      sel.addRange(del);
      document.execCommand('delete');

      if (before === '---') {
        document.execCommand('insertHTML', false, '<hr><p data-md-caret="1"><br></p>');
        const p = body.querySelector('p[data-md-caret="1"]');
        if (p) {
          p.removeAttribute('data-md-caret');
          const nr = document.createRange();
          nr.setStart(p, 0);
          nr.collapse(true);
          sel.removeAllRanges();
          sel.addRange(nr);
        }
      } else {
        document.execCommand('insertHTML', false, '<pre><code data-md-caret="1">&#8203;</code></pre><p><br></p>');
        const code = body.querySelector('code[data-md-caret="1"]');
        if (code) {
          code.removeAttribute('data-md-caret');
          const nr = document.createRange();
          if (code.firstChild) nr.setStart(code.firstChild, code.firstChild.length || 0);
          else nr.selectNodeContents(code);
          nr.collapse(false);
          sel.removeAllRanges();
          sel.addRange(nr);
        }
      }
      updateToolbarState();
      scheduleSave();
      return true;
    }

    if (!isSpace) return false;
    const shortcuts = {
      '#': () => document.execCommand('formatBlock', false, 'H1'),
      '##': () => document.execCommand('formatBlock', false, 'H2'),
      '###': () => document.execCommand('formatBlock', false, 'H3'),
      '-': () => document.execCommand('insertUnorderedList'),
      '*': () => document.execCommand('insertUnorderedList'),
      '1.': () => document.execCommand('insertOrderedList'),
      '>': () => document.execCommand('formatBlock', false, 'BLOCKQUOTE'),
    };
    const action = shortcuts[before];
    if (!action) return false;

    e.preventDefault();
    const del = document.createRange();
    del.setStart(textNode, 0);
    del.setEnd(textNode, range.startOffset);
    sel.removeAllRanges();
    sel.addRange(del);
    document.execCommand('delete');
    action();
    updateToolbarState();
    scheduleSave();
    return true;
  }

  function exitPreBlock(pre) {
    const body = getBody();
    const sel = window.getSelection();
    if (!body || !sel) return;
    let next = pre.nextElementSibling;
    if (!next) {
      next = document.createElement('p');
      next.innerHTML = '<br>';
      pre.after(next);
    }
    const r = document.createRange();
    r.setStart(next, 0);
    r.collapse(true);
    sel.removeAllRanges();
    sel.addRange(r);
    updateToolbarState();
    scheduleSave();
  }

  function handleBodyKeydown(e) {
    if (!e.ctrlKey && !e.metaKey && !e.altKey && handleFigureKey(e)) return;
    if ((e.ctrlKey || e.metaKey) && e.shiftKey && !e.altKey && e.key.toLowerCase() === 'h') {
      e.preventDefault();
      toggleSpoiler();
      return;
    }
    if (e.key === 'Escape' && hideAllSpoilers()) {
      e.preventDefault();
      return;
    }
    const sel = window.getSelection();
    const pre = sel?.anchorNode ? closestInBody(sel.anchorNode, 'PRE') : null;
    if (pre) {
      if (e.key === 'Tab') {
        e.preventDefault();
        document.execCommand('insertText', false, '  ');
        scheduleSave();
        return;
      }
      if (e.key === 'Enter') {
        e.preventDefault();
        if (e.shiftKey || e.ctrlKey || e.metaKey) {
          exitPreBlock(pre);
          return;
        }
        // Double-Enter on an empty trailing line exits the code block cleanly.
        if (sel.isCollapsed) {
          const r = sel.getRangeAt(0);
          const before = document.createRange();
          before.selectNodeContents(pre);
          before.setEnd(r.startContainer, r.startOffset);
          const after = document.createRange();
          after.selectNodeContents(pre);
          after.setStart(r.endContainer, r.endOffset);
          const preText = before.toString().replace(/\u200B/g, '');
          const postText = after.toString().replace(/\u200B/g, '');
          if (postText === '' && preText.endsWith('\n')) {
            document.execCommand('delete');
            exitPreBlock(pre);
            return;
          }
        }
        document.execCommand('insertText', false, '\n');
        scheduleSave();
        return;
      }
      if (e.key === 'Backspace' && sel.isCollapsed) {
        if (pre.textContent.replace(/\u200B/g, '') === '') {
          e.preventDefault();
          const r = document.createRange();
          r.selectNode(pre);
          sel.removeAllRanges();
          sel.addRange(r);
          document.execCommand('insertHTML', false, '<p><br></p>');
          updateToolbarState();
          scheduleSave();
          return;
        }
      }
      return;
    }

    if (tryMarkdownShortcut(e)) return;

    if (e.key === 'Tab') {
      if (sel && closestInBody(sel.anchorNode, 'LI')) {
        e.preventDefault();
        document.execCommand(e.shiftKey ? 'outdent' : 'indent');
        scheduleSave();
      }
      return;
    }

    if (e.key === 'Backspace') {
      if (sel && sel.isCollapsed) {
        const block = closestInBody(sel.anchorNode, 'H1, H2, H3, BLOCKQUOTE');
        if (block) {
          const r = sel.getRangeAt(0);
          const preRange = document.createRange();
          preRange.selectNodeContents(block);
          preRange.setEnd(r.startContainer, r.startOffset);
          if (preRange.toString().replace(/\u200B/g, '') === '') {
            e.preventDefault();
            document.execCommand('formatBlock', false, 'P');
            updateToolbarState();
            scheduleSave();
          }
        }
      }
    }
  }

  function bindPane() {
    clearTimeout(saveTimer);
    clearTimeout(deleteArmTimer);
    saveTimer = 0;
    deleteArmTimer = 0;
    dirty = false;
    lastRange = null;

    const pane = getPane();
    currentDocId = pane?.dataset.docId || null;
    if (currentDocId && pane.dataset.docVersion) {
      // A pane fetched while a save was in flight can carry an older version.
      const v = Math.max(Number(pane.dataset.docVersion), Number(docVersions.get(currentDocId) ?? 0));
      docVersions.set(currentDocId, String(v));
    }

    document.querySelectorAll('.doc-item').forEach((item) => {
      item.classList.toggle('active', item.dataset.docId === currentDocId);
    });

    const titleEl = getTitle();
    const bodyEl = getBody();
    const toolbar = pane?.querySelector('.doc-toolbar');

    if (titleEl) {
      titleEl.addEventListener('input', scheduleSave);
      titleEl.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          bodyEl?.focus();
        }
      });
    }

    if (bodyEl) {
      bodyEl.addEventListener('input', (e) => {
        if (bodyEl.innerHTML === '<br>') bodyEl.innerHTML = '';
        else tryInlineMarkdown(e);
        if (/^(insertFrom|history)/.test(e.inputType || '')) tidyImages();
        // Text typed into a hidden spoiler (at its edge) shows it.
        if (e.inputType === 'insertText' || e.inputType === 'insertCompositionText') {
          const sp = closestInBody(window.getSelection()?.anchorNode, SPOILER);
          if (sp) setShown(sp, true);
        }
        scheduleSave();
        updateToolbarState();
      });
      bodyEl.addEventListener('keydown', handleBodyKeydown);
      tidyImages();
      bodyEl.addEventListener('paste', handlePaste);
      bodyEl.addEventListener('pointerdown', onFigurePointerDown);
      bodyEl.addEventListener('click', onFigureClick);
      for (const type of ['dragover', 'dragleave', 'drop']) bodyEl.addEventListener(type, onImageDrag);
      bodyEl.addEventListener('pointerdown', onSpoilerPointerDown);
      bodyEl.addEventListener('click', onSpoilerClick);
      bodyEl.addEventListener('touchstart', onSpoilerTouchStart, { passive: true });
      bodyEl.addEventListener('touchend', onSpoilerTouchEnd);
      bodyEl.addEventListener('keyup', updateToolbarState);
      bodyEl.addEventListener('mouseup', updateToolbarState);
      bodyEl.addEventListener('focus', updateToolbarState);
    }

    if (toolbar) {
      const imageInput = toolbar.querySelector('.image-input');
      imageInput?.addEventListener('change', () => {
        const picked = [...imageInput.files];
        imageInput.value = '';
        insertImages(picked);
      });

      toolbar.addEventListener('mousedown', (e) => {
        const btn = e.target.closest('button');
        if (btn && !btn.classList.contains('tb-delete')) {
          e.preventDefault();
        }
      });

      toolbar.addEventListener('click', (e) => {
        const cmdBtn = e.target.closest('[data-cmd]');
        if (cmdBtn) {
          if (!restoreRange()) return;
          document.execCommand(cmdBtn.dataset.cmd);
          updateToolbarState();
          scheduleSave();
          return;
        }
        const blockBtn = e.target.closest('[data-block]');
        if (blockBtn) {
          toggleBlock(blockBtn.dataset.block);
          return;
        }
        const actionBtn = e.target.closest('[data-action="code"]');
        if (actionBtn) {
          toggleInlineCode();
          return;
        }
        if (e.target.closest('[data-action="spoiler"]')) {
          toggleSpoiler();
          return;
        }
        if (e.target.closest('[data-action="image"]')) {
          toolbar.querySelector('.image-input').click();
          return;
        }
        const stepBtn = e.target.closest('[data-size-step]');
        if (stepBtn) {
          const inp = getSizeInput();
          const cur = Number(inp?.value) || 16;
          applyFontSize(cur + Number(stepBtn.dataset.sizeStep));
          return;
        }
        const copyBtn = e.target.closest('[data-copy-md]');
        if (copyBtn) {
          copyMarkdown(copyBtn.dataset.copyMd);
          return;
        }
        const exportBtn = e.target.closest('[data-export-md]');
        if (exportBtn) {
          exportMarkdown(exportBtn.dataset.exportMd, exportBtn.dataset.filename);
          return;
        }
        const delBtn = e.target.closest('.tb-delete');
        if (delBtn) {
          if (delBtn.classList.contains('armed')) {
            clearTimeout(deleteArmTimer);
            dirty = false;
            clearTimeout(saveTimer);
            dropQueuedSaves(currentDocId);
            htmx.ajax('DELETE', delBtn.dataset.deleteUrl, { target: '#docs-app', swap: 'outerHTML' });
          } else {
            delBtn.classList.add('armed');
            clearTimeout(deleteArmTimer);
            deleteArmTimer = setTimeout(() => delBtn.classList.remove('armed'), 3000);
          }
        }
      });

      const sizeInput = getSizeInput();
      if (sizeInput) {
        sizeInput.addEventListener('change', () => applyFontSize(sizeInput.value));
        sizeInput.addEventListener('keydown', (e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            applyFontSize(sizeInput.value);
          }
        });
      }
    }

    if (pane?.dataset.focusTitle === 'true' && titleEl) {
      titleEl.focus();
    }
  }

  // ---- global delegated events ----

  document.addEventListener('selectionchange', () => {
    markSelectedFigure();
    if (!selectionInsideBody()) return;
    showSpoilerAtCaret();
    updateToolbarState();
  });

  document.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      if (currentDocId) {
        e.preventDefault();
        saveNow(false);
      }
    }
  });

  document.addEventListener('change', (e) => {
    const sel = e.target.closest('.doc-folder-select');
    if (!sel) return;
    const docId = sel.dataset.docId;
    const folderId = sel.value;
    if (folderId) expandFolder(folderId);
    htmx.ajax('POST', `/docs/${docId}/move`, {
      target: '#doc-tree',
      swap: 'outerHTML',
      values: { folder_id: folderId, active_doc_id: currentDocId || docId },
    });
  });

  document.addEventListener('click', (e) => {
    // Back to the list (phones). Pop the entry htmx pushed when the note was
    // opened, so the system back gesture and this button stay in sync.
    if (e.target.closest('[data-doc-back]')) {
      if (dirty) saveNow(false);
      if (history.state?.fromList) {
        e.preventDefault();
        history.back(); // handled without a reload, see popstate below
      } else if (dirty || hasUnsafePendingSave()) {
        // A full navigation would cut off the save; keepalive survives it.
        saveNow(true);
      }
      return;
    }

    // Folder sidebar actions
    if (e.target.closest('[data-new-folder]')) {
      openNewFolderInput('');
      return;
    }

    const newDocIn = e.target.closest('[data-new-doc-in]');
    if (newDocIn) {
      e.stopPropagation();
      const folderId = newDocIn.dataset.newDocIn;
      if (dirty) saveNow(false);
      expandFolder(folderId);
      htmx.ajax('POST', '/docs', {
        target: '#docs-app',
        swap: 'outerHTML',
        values: { folder_id: folderId },
      });
      return;
    }

    const newSub = e.target.closest('[data-new-subfolder]');
    if (newSub) {
      e.stopPropagation();
      openNewFolderInput(newSub.dataset.newSubfolder);
      return;
    }

    const renameBtn = e.target.closest('[data-rename-folder]');
    if (renameBtn) {
      e.stopPropagation();
      openRenameFolderInput(renameBtn.dataset.renameFolder, renameBtn.dataset.folderName || '');
      return;
    }

    const delFolderBtn = e.target.closest('[data-delete-folder]');
    if (delFolderBtn) {
      e.stopPropagation();
      const folderId = delFolderBtn.dataset.deleteFolder;
      if (delFolderBtn.classList.contains('armed')) {
        clearTimeout(folderDeleteArmTimer);
        const set = readCollapsed();
        set.delete(String(folderId));
        writeCollapsed(set);
        htmx.ajax('DELETE', `/folders/${folderId}`, {
          target: '#doc-tree',
          swap: 'outerHTML',
          values: { active_doc_id: currentDocId || '' },
        });
      } else {
        document.querySelectorAll('.folder-del.armed').forEach((b) => b.classList.remove('armed'));
        delFolderBtn.classList.add('armed');
        clearTimeout(folderDeleteArmTimer);
        folderDeleteArmTimer = setTimeout(() => delFolderBtn.classList.remove('armed'), 3000);
      }
      return;
    }

    const folderRow = e.target.closest('.folder-row');
    if (folderRow && !folderRow.classList.contains('editing') && !e.target.closest('.folder-actions')) {
      const id = folderRow.dataset.folderId;
      const branch = folderRow.closest('.folder-branch');
      setFolderCollapsed(id, !branch?.classList.contains('collapsed'));
      return;
    }

    if (e.target.closest('.new-doc-btn, .new-doc-cta, [data-new-doc-in]') && onList()) {
      openingFromList = true;
    }

    const item = e.target.closest('.doc-item');
    if (item) {
      // htmx loads the note and pushes its URL; phones switch to it once it
      // has arrived (afterSwap), so the previous note is never editable.
      if (onList()) openingFromList = true;
      if (item.dataset.docId === currentDocId) {
        e.preventDefault();
        showDoc(true);
        return;
      }
      if (dirty) saveNow(false);
      document.querySelectorAll('.doc-item').forEach((el) => {
        el.classList.toggle('active', el === item);
      });
    }
  });

  // Drag & drop events delegated on document so they survive #doc-tree swaps.
  document.addEventListener('dragstart', (e) => {
    if (e.target.closest?.(`.doc-body ${FIGURE}`)) {
      e.preventDefault();
      return;
    }
    const docItem = e.target.closest('.doc-item[draggable="true"]');
    const folderRow = e.target.closest('.folder-row[draggable="true"]');
    if (docItem) {
      dragState = { type: 'doc', id: docItem.dataset.docId };
      docItem.classList.add('dragging');
    } else if (folderRow && !folderRow.classList.contains('editing')) {
      dragState = { type: 'folder', id: folderRow.dataset.folderId };
      folderRow.classList.add('dragging');
    } else {
      return;
    }
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', `${dragState.type}:${dragState.id}`);
    getTree()?.classList.add('is-dragging');
  });

  document.addEventListener('dragover', (e) => {
    if (!dragState) return;
    const folderRow = e.target.closest('.folder-row');
    if (folderRow) {
      const targetId = folderRow.dataset.folderId;
      if (isInvalidFolderDrop(targetId)) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = 'move';
      document.querySelectorAll('.drop-target').forEach((el) => {
        if (el !== folderRow) el.classList.remove('drop-target');
      });
      folderRow.classList.add('drop-target');
      return;
    }
    const rootZone = e.target.closest('[data-drop-root]');
    if (rootZone) {
      e.preventDefault();
      e.dataTransfer.dropEffect = 'move';
      document.querySelectorAll('.drop-target').forEach((el) => {
        if (el !== rootZone) el.classList.remove('drop-target');
      });
      rootZone.classList.add('drop-target');
    }
  });

  document.addEventListener('dragleave', (e) => {
    const target = e.target.closest('.folder-row, [data-drop-root]');
    if (target && !target.contains(e.relatedTarget)) {
      target.classList.remove('drop-target');
    }
  });

  document.addEventListener('drop', (e) => {
    if (!dragState) return;
    const folderRow = e.target.closest('.folder-row');
    const rootZone = e.target.closest('[data-drop-root]');
    if (folderRow) {
      e.preventDefault();
      const targetId = folderRow.dataset.folderId;
      clearDragVisuals();
      if (!isInvalidFolderDrop(targetId)) moveDraggedTo(targetId);
      dragState = null;
      return;
    }
    if (rootZone) {
      e.preventDefault();
      clearDragVisuals();
      moveDraggedTo('');
      dragState = null;
    }
  });

  document.addEventListener('dragend', () => {
    clearDragVisuals();
    dragState = null;
  });

  document.body.addEventListener('htmx:beforeRequest', (e) => {
    if (dirty && e.detail.elt?.closest('.new-doc-btn, .new-doc-cta, .doc-item')) {
      saveNow(false);
    }
  });

  // Edits (or finished uploads) since that click, before the note is replaced.
  document.body.addEventListener('htmx:beforeSwap', (e) => {
    if (dirty && ['doc-pane', 'docs-app'].includes(e.detail.target?.id)) saveNow(false);
  });

  const EASE = 'cubic-bezier(0.2, 0, 0, 1)';
  const reducedMotion = () => matchMedia('(prefers-reduced-motion: reduce)').matches;
  const anim = (el, keyframes, duration) => {
    if (!el || reducedMotion() || typeof el.animate !== 'function') return null;
    return el.animate(keyframes, { duration, easing: EASE });
  };

  document.body.addEventListener('htmx:afterSwap', (e) => {
    const id = e.detail.target?.id;
    // htmx applies the new #docs-app class only at settle; a freshly created
    // note must be visible now so its title can take focus.
    if (id === 'doc-pane' || (id === 'docs-app' && getPane()?.dataset.focusTitle === 'true')) showDoc(true);
    if (id === 'doc-pane' || id === 'docs-app') {
      bindPane();
      anim(getPane()?.querySelector('.doc-sheet, .doc-empty-inner'), [
        { opacity: 0, transform: 'translateY(3px)' },
        { opacity: 1, transform: 'none' },
      ], 130);
    }
    if (id === 'doc-tree' || id === 'docs-app') {
      applyCollapseState();
      syncSidebarPreview();
    }
  });

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden' && dirty) saveNow(true);
  });
  window.addEventListener('pagehide', () => {
    if (dirty) saveNow(true);
  });
  // Flush on the way out; warn when something could still be lost (a note too
  // large for a keepalive request, or saves still queued behind a running one).
  window.addEventListener('beforeunload', (e) => {
    if (dirty) saveNow(true);
    if (hasUnsafePendingSave()) {
      e.preventDefault();
      e.returnValue = '';
    }
  });
  // htmx history caching is disabled (full reload on Back/Forward); rebind
  // anyway in case a cached snapshot is ever restored over this document.
  document.body.addEventListener('htmx:historyRestore', () => {
    bindPane();
    applyCollapseState();
  });

  // Tag the entry htmx pushed for a note opened from the phone list.
  document.body.addEventListener('htmx:pushedIntoHistory', () => {
    if (!openingFromList) return;
    openingFromList = false;
    history.replaceState({ ...history.state, fromList: true }, '');
  });
  // Back to /docs on a phone just shows the list again. Runs in the capture
  // phase so htmx's own popstate handler (a full reload) never sees it.
  window.addEventListener('popstate', (e) => {
    if (location.pathname !== '/docs' || !getApp()) return;
    e.stopImmediatePropagation();
    if (dirty) saveNow(false);
    showDoc(false);
  }, true);

  bindPane();
  applyCollapseState();
}
