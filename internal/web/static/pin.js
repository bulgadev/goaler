{
  // Older builds let htmx cache private page HTML in sessionStorage; drop it.
  try { sessionStorage.removeItem('htmx-history-cache'); } catch {}

  const root = document.querySelector('.pinpad');
  const mode = root.dataset.mode;
  const title = root.querySelector('.pin-title');
  const sub = root.querySelector('.pin-sub');
  const dotsEl = root.querySelector('.dots');
  const dots = [...root.querySelectorAll('.dot')];
  const del = root.querySelector('.pin-del');
  const keys = [...root.querySelectorAll('.key')];

  // Each flow is a list of steps. verify: POST the code to that URL.
  // fresh: remember as the new code. confirm: must match the fresh one.
  const flows = {
    unlock: [{ t: 'Enter Passcode', verify: '/lock' }],
    set: [{ t: 'Enter a passcode', fresh: true }, { t: 'Re-enter your passcode', confirm: true }],
    change: [
      { t: 'Enter your old passcode', verify: '/settings/passcode/check' },
      { t: 'Enter your new passcode', fresh: true },
      { t: 'Re-enter your new passcode', confirm: true },
    ],
    off: [{ t: 'Enter Passcode', verify: '/settings/passcode/off' }],
  };
  // Unlocking in place (e.g. the gate served this pad at /docs/42) returns there.
  const exitTo = mode === 'unlock'
    ? (location.pathname !== '/lock' ? location.pathname + location.search : '/')
    : '/settings';
  const steps = flows[mode];

  let step = 0, entry = '', fresh = '', current = '', busy = false, lockedUntil = 0, timer = 0;

  const post = (url, data) => fetch(url, {
    method: 'POST',
    headers: { 'HX-Request': 'true' },
    body: new URLSearchParams(data),
  }).then((r) => {
    // Too many wrong passcodes signs the account out everywhere.
    const to = r.headers.get('HX-Redirect');
    if (to) { location.href = to; return new Promise(() => {}); }
    return r;
  });

  function render() {
    title.textContent = steps[step].t;
    dots.forEach((d, i) => d.classList.toggle('on', i < entry.length));
    del.textContent = entry ? 'Delete' : (mode === 'unlock' ? '' : 'Cancel');
    const locked = Date.now() < lockedUntil;
    keys.forEach((k) => { k.disabled = locked; });
  }

  function shake(msg) {
    busy = true;
    dotsEl.classList.remove('shake');
    void dotsEl.offsetWidth; // restart the animation
    dotsEl.classList.add('shake');
    setTimeout(() => {
      entry = '';
      busy = false;
      sub.textContent = msg || '';
      render();
    }, 450);
  }

  function lockout(seconds) {
    lockedUntil = Date.now() + seconds * 1000;
    clearInterval(timer);
    const tick = () => {
      const left = Math.ceil((lockedUntil - Date.now()) / 1000);
      if (left <= 0) {
        clearInterval(timer);
        sub.textContent = '';
        render();
        return;
      }
      sub.textContent = left >= 60
        ? `Try again in ${Math.ceil(left / 60)} minute${left > 60 ? 's' : ''}`
        : `Try again in ${left}s`;
    };
    tick();
    render();
    timer = setInterval(tick, 1000);
  }

  function next() {
    entry = '';
    step++;
    if (step >= steps.length) return finish();
    sub.textContent = '';
    render();
    if (!matchMedia('(prefers-reduced-motion: reduce)').matches && typeof title.animate === 'function') {
      title.animate(
        [{ opacity: 0, transform: 'translateX(8px)' }, { opacity: 1, transform: 'none' }],
        { duration: 160, easing: 'cubic-bezier(0.2, 0, 0, 1)' },
      );
    }
  }

  async function finish() {
    if (mode === 'set' || mode === 'change') {
      const r = await post('/settings/passcode', { current, pin: fresh });
      if (!r.ok) {
        step = 0;
        return shake('Something went wrong. Try again.');
      }
    }
    location.replace(exitTo);
  }

  async function commit() {
    const s = steps[step];
    if (s.fresh) {
      fresh = entry;
      return next();
    }
    if (s.confirm) {
      if (entry === fresh) return next();
      step = steps.findIndex((x) => x.fresh);
      return shake('Passcodes did not match. Try again.');
    }
    busy = true;
    let r;
    try {
      r = await post(s.verify, { pin: entry });
    } catch {
      busy = false;
      return shake('');
    }
    busy = false;
    if (r.status === 204) {
      current = entry;
      return next();
    }
    if (r.status === 429) {
      shake('');
      return setTimeout(() => lockout(Number(r.headers.get('Retry-After')) || 60), 460);
    }
    shake('');
  }

  function press(d) {
    if (busy || entry.length >= 4 || Date.now() < lockedUntil) return;
    entry += d;
    render();
    if (entry.length === 4) {
      busy = true;
      setTimeout(() => { busy = false; commit(); }, 150); // let the last dot fill
    }
  }

  function back() {
    if (busy) return;
    if (entry) {
      entry = entry.slice(0, -1);
      render();
    } else if (mode !== 'unlock') {
      location.href = exitTo;
    }
  }

  keys.forEach((k) => k.addEventListener('click', () => press(k.dataset.d)));
  del.addEventListener('click', back);
  document.addEventListener('keydown', (e) => {
    if (e.key >= '0' && e.key <= '9') {
      const k = keys.find((x) => x.dataset.d === e.key);
      k?.classList.add('down');
      setTimeout(() => k?.classList.remove('down'), 120);
      press(e.key);
    } else if (e.key === 'Backspace') back();
    else if (e.key === 'Escape' && mode !== 'unlock') location.href = exitTo;
  });

  render();
}
