// Copy the one-time recovery key to the clipboard.
{
  const btn = document.getElementById('recovery-copy');
  const key = btn && document.getElementById(btn.dataset.target);
  if (btn && key) {
    btn.addEventListener('click', async () => {
      const text = key.textContent.trim();
      try {
        await navigator.clipboard.writeText(text);
        btn.textContent = 'Copied';
      } catch {
        // No clipboard access (e.g. plain http): select it for Ctrl+C.
        const range = document.createRange();
        range.selectNodeContents(key);
        const sel = getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
        btn.textContent = 'Selected';
      }
      setTimeout(() => { btn.textContent = 'Copy'; }, 2000);
    });
  }
}
