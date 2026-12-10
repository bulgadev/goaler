// Fill the hidden timezone field on the sign-in / sign-up forms.
try {
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const el = document.getElementById('tz-input');
  if (tz && el) el.value = tz;
} catch {}
