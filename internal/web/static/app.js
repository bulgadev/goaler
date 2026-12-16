{
  const modal = document.getElementById('modal');
  // The FAB opens a menu on the Todo page; on the calendar it is a plain button.
  const wrap = document.querySelector('.fab-menu')?.closest('.fab-wrap');
  const fab = wrap?.querySelector('.fab');

  const EASE = 'cubic-bezier(0.2, 0, 0, 1)';
  const reducedMotion = () => matchMedia('(prefers-reduced-motion: reduce)').matches;
  const anim = (el, keyframes, duration) => {
    if (!el || reducedMotion() || typeof el.animate !== 'function') return null;
    return el.animate(keyframes, { duration, easing: EASE });
  };

  if (wrap) {
    const setMenu = (open) => {
      wrap.classList.toggle('open', open);
      fab.setAttribute('aria-expanded', String(open));
    };
    fab.addEventListener('click', (e) => {
      e.stopPropagation();
      setMenu(!wrap.classList.contains('open'));
    });
    document.addEventListener('click', (e) => {
      if (!wrap.contains(e.target) || e.target.closest('.fab-menu button')) setMenu(false);
    });
    document.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') setMenu(false);
    });
  }

  const grow = (t) => {
    t.style.height = 'auto';
    t.style.height = t.scrollHeight + 'px';
  };

  let closeTimer = 0;
  const cancelClose = () => {
    clearTimeout(closeTimer);
    closeTimer = 0;
    modal.classList.remove('closing');
  };
  const closeModal = () => {
    if (!modal.open || modal.classList.contains('closing')) return;
    if (reducedMotion()) {
      modal.close();
      return;
    }
    modal.classList.add('closing');
    const finish = () => {
      if (!modal.classList.contains('closing')) return;
      cancelClose();
      if (modal.open) modal.close();
    };
    modal.addEventListener('animationend', (e) => {
      if (e.target === modal) finish();
    }, { once: true });
    closeTimer = setTimeout(finish, 140);
  };

  // FLIP snapshots for smooth reordering of goals and notes across htmx swaps.
  let goalFlip = null;
  let noteFlip = null;
  let lastPoints = document.querySelector('#points span')?.textContent ?? null;

  const checkPointsPulse = () => {
    const pts = document.getElementById('points');
    const num = pts?.querySelector('span');
    if (!num) return;
    const cur = num.textContent;
    if (lastPoints !== null && cur !== lastPoints) {
      const up = Number(cur) >= Number(lastPoints);
      anim(pts.querySelector('.i'), [
        { transform: 'scale(1)' },
        { transform: 'scale(1.2)', offset: 0.5 },
        { transform: 'scale(1)' },
      ], 220);
      anim(num, [
        { opacity: 0.55, transform: `translateY(${up ? '-2px' : '2px'})` },
        { opacity: 1, transform: 'none' },
      ], 160);
    }
    lastPoints = cur;
  };

  document.body.addEventListener('htmx:beforeSwap', (e) => {
    const id = e.detail.target?.id;
    const trigger = e.detail.requestConfig?.elt || e.detail.elt;
    if (id === 'goals') {
      const rects = new Map();
      const counts = new Map();
      for (const el of e.detail.target.querySelectorAll('[data-goal-id]')) {
        rects.set(el.dataset.goalId, el.getBoundingClientRect());
        counts.set(el.dataset.goalId, el.querySelector('.count')?.textContent || '');
      }
      const tickGoalId = trigger?.closest?.('.tick')
        ? trigger.closest('[data-goal-id]')?.dataset.goalId || null
        : null;
      goalFlip = { rects, counts, tickGoalId };
    } else if (id === 'notes') {
      const rects = new Map();
      for (const el of e.detail.target.querySelectorAll('[data-note-id]')) {
        rects.set(el.dataset.noteId, el.getBoundingClientRect());
      }
      const pinNoteId = trigger?.closest?.('.pin')
        ? trigger.closest('[data-note-id]')?.dataset.noteId || null
        : null;
      noteFlip = { rects, pinNoteId };
    }
  });

  const clearFlips = () => { goalFlip = null; noteFlip = null; };
  document.body.addEventListener('htmx:swapError', clearFlips);
  document.body.addEventListener('htmx:responseError', clearFlips);
  document.body.addEventListener('htmx:oobAfterSwap', checkPointsPulse);

  // Popup content arrives via htmx into <dialog id="modal">, then opens.
  document.body.addEventListener('htmx:afterSwap', (e) => {
    checkPointsPulse();

    if (e.detail.target === modal) {
      cancelClose();
      if (!modal.open) modal.showModal();
      modal.querySelectorAll('textarea').forEach(grow);
      const f = modal.querySelector('[autofocus]');
      if (f) {
        f.focus();
        if (f.value) f.setSelectionRange(f.value.length, f.value.length);
      }
      return;
    }

    if (goalFlip && e.detail.target?.id === 'goals') {
      const snap = goalFlip;
      goalFlip = null;
      const root = document.getElementById('goals');
      if (root && !reducedMotion()) {
        if (snap.rects.size === 0) {
          anim(root.querySelector('.goals'), [
            { opacity: 0, transform: 'translateY(-4px)' },
            { opacity: 1, transform: 'none' },
          ], 160);
        } else {
          for (const el of root.querySelectorAll('[data-goal-id]')) {
            const id = el.dataset.goalId;
            const prev = snap.rects.get(id);
            if (prev) {
              const cur = el.getBoundingClientRect();
              const dx = prev.left - cur.left;
              const dy = prev.top - cur.top;
              if (Math.abs(dx) > 0.5 || Math.abs(dy) > 0.5) {
                anim(el, [
                  { transform: `translate(${dx}px, ${dy}px)` },
                  { transform: 'none' },
                ], 200);
              }
            } else {
              anim(el, [
                { opacity: 0, transform: 'translateY(-4px)' },
                { opacity: 1, transform: 'none' },
              ], 160);
            }
            if (id === snap.tickGoalId) {
              anim(el.querySelector('.tick .i'), [
                { transform: 'scale(.82)' },
                { transform: 'scale(1.14)', offset: 0.6 },
                { transform: 'scale(1)' },
              ], 200);
            }
            const countEl = el.querySelector('.count');
            if (countEl && countEl.textContent !== (snap.counts.get(id) || '')) {
              anim(countEl, [
                { transform: 'scale(1.18)' },
                { transform: 'scale(1)' },
              ], 160);
            }
          }
        }
      }
      return;
    }

    if (noteFlip && e.detail.target?.id === 'notes') {
      const snap = noteFlip;
      noteFlip = null;
      const root = document.getElementById('notes');
      if (root && !reducedMotion()) {
        for (const el of root.querySelectorAll('[data-note-id]')) {
          const id = el.dataset.noteId;
          const prev = snap.rects.get(id);
          if (prev) {
            const cur = el.getBoundingClientRect();
            const dx = prev.left - cur.left;
            const dy = prev.top - cur.top;
            if (Math.abs(dx) > 0.5 || Math.abs(dy) > 0.5) {
              const a = anim(el, [
                { transform: `translate(${dx}px, ${dy}px)` },
                { transform: 'none' },
              ], 210);
              if (a && id === snap.pinNoteId) {
                el.style.zIndex = '2';
                a.onfinish = () => { el.style.zIndex = ''; };
              }
            }
          } else {
            anim(el, [
              { opacity: 0, transform: 'scale(.97)' },
              { opacity: 1, transform: 'none' },
            ], 160);
          }
        }
      }
    }
  });
  modal.addEventListener('input', (e) => {
    if (e.target.tagName === 'TEXTAREA') grow(e.target);
  });

  // Server sends HX-Trigger: closeModal after a successful save or delete.
  document.body.addEventListener('closeModal', closeModal);
  modal.addEventListener('cancel', (e) => {
    e.preventDefault();
    closeModal();
  });
  // The flags popup saves as you go. On close, send what's still typed
  // (a rename without blur, a new flag without Enter), then redraw the list
  // so the bar and the goal rows pick up every change.
  const flushFlags = (sheet) => {
    const send = (url, method, name) =>
      fetch(url, { method, body: new URLSearchParams({ name }) }).catch(() => {});
    const reqs = [];
    for (const row of sheet.querySelectorAll('form.tag-row')) {
      const input = row.querySelector('.tag-name');
      const name = input?.value.trim();
      if (!name || input.value === input.defaultValue) continue;
      if (row.hasAttribute('hx-put')) reqs.push(send(row.getAttribute('hx-put'), 'PUT', name));
      else reqs.push(send('/tags', 'POST', name));
    }
    Promise.all(reqs).then(() => htmx.ajax('GET', '/goals/list', { target: '#goals', swap: 'outerHTML' }));
  };

  modal.addEventListener('close', () => {
    cancelClose();
    const sheet = modal.querySelector('.tags-sheet');
    if (sheet) flushFlags(sheet);
    modal.innerHTML = '';
  });

  modal.addEventListener('click', (e) => {
    if (e.target.closest('[data-close-modal]')) closeModal();
  });

  // Goal popup flag menu (Keep's "Label note"): the flag button in the bar
  // opens a short list; typing filters it or offers to create the name.
  const flagMenu = () => {
    const menu = modal.querySelector('.flag-menu');
    if (!menu) return null;
    const form = menu.closest('form');
    return {
      menu, form,
      find: menu.querySelector('.flag-find'),
      create: menu.querySelector('.flag-create'),
      toggle: form.querySelector('.flag-toggle'),
      tag: form.querySelector('input[name=tag]'),
      newTag: form.querySelector('input[name=new_tag]'),
    };
  };
  const setFlagMenu = (m, open) => {
    m.menu.hidden = !open;
    m.toggle.setAttribute('aria-expanded', String(open));
    if (open) {
      m.find.value = '';
      filterFlags(m);
      m.find.focus();
      anim(m.menu, [{ opacity: 0, transform: 'translateY(-4px)' }, { opacity: 1, transform: 'none' }], 140);
    }
  };
  const filterFlags = (m) => {
    const q = m.find.value.trim();
    const lq = q.toLowerCase();
    let exact = false;
    for (const opt of m.menu.querySelectorAll('.flag-opt[data-id]')) {
      const name = opt.dataset.name.toLowerCase();
      opt.hidden = lq !== '' && !name.includes(lq);
      if (name === lq) exact = true;
    }
    m.create.hidden = q === '' || exact;
    m.create.querySelector('span').textContent = `Create "${q}"`;
  };
  // Show the pick on the bar button: its flag in color, its name beside it.
  const pickFlag = (m, name, color) => {
    m.toggle.className = 'flag-toggle' + (name ? ` set f-${color}` : '');
    m.toggle.querySelector('span').textContent = name;
    for (const opt of m.menu.querySelectorAll('.flag-opt[data-id]')) {
      opt.setAttribute('aria-selected', String(opt.dataset.id === m.tag.value && !m.newTag.value));
    }
    setFlagMenu(m, false);
    m.toggle.focus();
  };
  const chooseFlag = (m, opt) => {
    if (opt === m.create) {
      m.tag.value = '';
      m.newTag.value = m.find.value.trim();
      pickFlag(m, m.newTag.value, m.menu.dataset.newColor);
      return;
    }
    const again = opt.getAttribute('aria-selected') === 'true';
    m.newTag.value = '';
    m.tag.value = again ? '' : opt.dataset.id;
    const color = [...opt.classList].find((c) => c.startsWith('f-'))?.slice(2) || '';
    pickFlag(m, again ? '' : opt.dataset.name, color);
  };

  modal.addEventListener('click', (e) => {
    const m = flagMenu();
    if (!m) return;
    if (e.target.closest('.flag-toggle')) {
      setFlagMenu(m, m.menu.hidden);
      return;
    }
    const opt = e.target.closest('.flag-opt');
    if (opt) chooseFlag(m, opt);
  });
  modal.addEventListener('input', (e) => {
    if (e.target.classList.contains('flag-find')) filterFlags(flagMenu());
  });
  modal.addEventListener('keydown', (e) => {
    if (!e.target.closest?.('.flag-menu')) return;
    const m = flagMenu();
    if (e.key === 'Escape') {
      // Closes the menu, not the popup.
      e.preventDefault();
      e.stopPropagation();
      setFlagMenu(m, false);
      m.toggle.focus();
    } else if (e.key === 'Enter' && e.target === m.find) {
      // Enter takes the first visible row (an exact match before "Create").
      e.preventDefault();
      const first = [...m.menu.querySelectorAll('.flag-opt')].find((o) => !o.hidden);
      if (first && m.find.value.trim()) chooseFlag(m, first);
    } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      const opts = [...m.menu.querySelectorAll('.flag-opt')].filter((o) => !o.hidden);
      const items = [m.find, ...opts];
      const i = items.indexOf(e.target);
      const next = items[Math.min(Math.max(i + (e.key === 'ArrowDown' ? 1 : -1), 0), items.length - 1)];
      if (next) {
        e.preventDefault();
        next.focus();
      }
    }
  });

  // A new color pops a little, so the tap reads as the cause.
  document.body.addEventListener('htmx:afterSwap', (e) => {
    const row = e.detail.target;
    if (!row?.classList?.contains('tag-row') || row.isConnected) return;
    const fresh = modal.querySelector(`form.tag-row[hx-put="${row.getAttribute('hx-put')}"] .flag-btn`);
    if (fresh && fresh.className !== row.querySelector('.flag-btn')?.className) {
      anim(fresh.querySelector('.i'), [{ transform: 'scale(.8)' }, { transform: 'scale(1.12)', offset: 0.6 }, { transform: 'scale(1)' }], 200);
    }
  });

  // Open a note card (but not when its pin button was clicked). Done here rather
  // than with an hx-trigger filter, which would need eval (blocked by the CSP).
  document.addEventListener('click', (e) => {
    const card = e.target.closest('.note[data-note-id]');
    if (card && !e.target.closest('.pin')) htmx.trigger(card, 'open-note');
  });

  // The pin in the note popup flips in place; the grid behind it re-renders.
  document.body.addEventListener('htmx:afterRequest', (e) => {
    const btn = e.detail.elt;
    if (e.detail.successful && btn?.classList?.contains('pin-toggle')) {
      btn.setAttribute('aria-pressed', String(btn.getAttribute('aria-pressed') !== 'true'));
    }
  });

  // Ctrl/Cmd+Enter saves the note and event popups.
  modal.addEventListener('keydown', (e) => {
    if (e.key !== 'Enter' || !(e.ctrlKey || e.metaKey)) return;
    const form = e.target.closest('form.note-sheet, form.event-sheet');
    if (!form) return;
    e.preventDefault();
    form.requestSubmit();
  });

  // Clicking outside the popup saves, like Keep. Escape discards.
  modal.addEventListener('click', (e) => {
    if (e.target !== modal) return;
    if (modal.querySelector('.tags-sheet')) {
      closeModal();
      return;
    }
    const form = modal.querySelector('form');
    if (form && form.checkValidity()) form.requestSubmit();
    else closeModal();
  });
}
