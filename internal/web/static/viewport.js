// iOS overlays the on-screen keyboard instead of resizing the page (Android
// resizes, via interactive-widget=resizes-content). --kb is the height the
// keyboard covers, so bottom bars and sheets can sit above it.
if (window.visualViewport) {
  const vv = window.visualViewport;
  const sync = () => {
    const kb = Math.max(0, window.innerHeight - vv.height - vv.offsetTop);
    document.documentElement.style.setProperty('--kb', `${Math.round(kb)}px`);
  };
  vv.addEventListener('resize', sync);
  vv.addEventListener('scroll', sync);
}
