// Shared by the sticky note popup (app.js) and the notes editor (docs.js).
window.goalerImages = (() => {
  const TYPES = ['image/jpeg', 'image/png', 'image/gif', 'image/webp'];
  const MAX_BYTES = 10 * 1024 * 1024;
  const PATH = /^\/images\/([A-Za-z0-9_-]{22})$/;

  // The image files in a paste or drop.
  const files = (dt) => [...(dt?.files || [])].filter((f) => f.type.startsWith('image/'));
  const hasFiles = (dt) => [...(dt?.types || [])].includes('Files');

  // upload sends one file and resolves to {id, url, thumb_url, width, height}.
  // It rejects with an Error whose message can be shown.
  async function upload(file) {
    if (!TYPES.includes(file.type)) throw new Error('Use a JPEG, PNG, GIF or WebP image.');
    if (file.size > MAX_BYTES) throw new Error('Images can be up to 10 MB.');
    const body = new FormData();
    body.append('file', file);
    let r;
    try {
      r = await fetch('/images', { method: 'POST', headers: { 'HX-Request': 'true' }, body });
    } catch {
      throw new Error('Upload failed. Check your connection.');
    }
    if (r.status === 401) {
      location.href = r.headers.get('HX-Redirect') || '/login';
      throw new Error('Sign in again.');
    }
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(data.message || 'Upload failed.');
    return data;
  }

  // idFrom reads an image id from a src of this site, absolute or not (a
  // browser makes copied URLs absolute). '' for anything else.
  function idFrom(src) {
    try {
      const u = new URL(src, location.origin);
      return (u.origin === location.origin && PATH.exec(u.pathname)?.[1]) || '';
    } catch {
      return '';
    }
  }

  // zoom shows an image over the page; a click or Esc closes it.
  function zoom(src, alt = '') {
    const d = document.createElement('dialog');
    d.className = 'lightbox';
    d.setAttribute('aria-label', alt || 'Image');
    const img = document.createElement('img');
    img.src = src;
    img.alt = alt;
    d.append(img);
    d.addEventListener('click', () => d.close());
    d.addEventListener('close', () => d.remove());
    document.body.append(d);
    d.showModal();
  }

  return { files, hasFiles, upload, idFrom, zoom };
})();
