// Copy one-time secrets (recovery keys, personal access tokens) and URLs to the clipboard.
{
  const bindCopy = (btn) => {
    const targetId = btn.dataset.copyTarget || btn.dataset.target;
    const el = targetId && document.getElementById(targetId);
    if (!el) return;
    const orig = btn.textContent;
    btn.addEventListener('click', async () => {
      const text = el.textContent.trim();
      try {
        await navigator.clipboard.writeText(text);
        btn.textContent = 'Copied';
      } catch {
        // No clipboard access (e.g. plain http): select it for Ctrl+C.
        const range = document.createRange();
        range.selectNodeContents(el);
        const sel = getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
        btn.textContent = 'Selected';
      }
      setTimeout(() => { btn.textContent = orig; }, 2000);
    });
  };

  const legacy = document.getElementById('recovery-copy');
  if (legacy) bindCopy(legacy);
  document.querySelectorAll('[data-copy-target]').forEach(bindCopy);
}
