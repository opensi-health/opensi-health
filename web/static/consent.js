/* The cookie choice. The layout loads this file, before the analytics files,
   only when a setting that can set a cookie is on (POSTHOG_KEY or
   GOOGLE_TAG_ID).

   No analytics cookie is set unless the visitor accepts. With no choice, or
   after Decline, the analytics files count the visit without a cookie and
   this file removes analytics cookies an earlier visit left. The choice
   itself is kept in localStorage; it is not a cookie and is sent to nobody.

   window.opensiConsent.granted()   the choice at this moment
   document event "opensi:consent"  fired on each choice; detail.granted */
(function () {
  var KEY = 'opensi_consent';
  var choice = '';
  try {
    var v = localStorage.getItem(KEY);
    if (v === 'granted' || v === 'denied') choice = v;
  } catch (e) { /* no storage: the notice shows on each page */ }

  window.opensiConsent = { granted: function () { return choice === 'granted'; } };

  /* Analytics cookies and stored identifiers: Google Analytics (_ga...) and
     PostHog (ph_...). */
  function clear() {
    var host = location.hostname.split('.');
    var domains = [''];
    for (var i = 0; i < host.length - 1; i++) domains.push('; domain=.' + host.slice(i).join('.'));
    document.cookie.split(';').forEach(function (c) {
      var name = c.split('=')[0].trim();
      if (name.indexOf('_ga') !== 0 && name.indexOf('ph_') !== 0) return;
      domains.forEach(function (d) {
        document.cookie = name + '=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/' + d;
      });
    });
    try {
      Object.keys(localStorage).forEach(function (k) { if (k.indexOf('ph_') === 0) localStorage.removeItem(k); });
    } catch (e) { /* no storage */ }
  }

  function show(on) {
    var b = document.getElementById('consent');
    if (b) b.hidden = !on;
  }

  function choose(granted) {
    choice = granted ? 'granted' : 'denied';
    try { localStorage.setItem(KEY, choice); } catch (e) { /* no storage */ }
    document.dispatchEvent(new CustomEvent('opensi:consent', { detail: { granted: granted } }));
    if (!granted) clear();
    show(false);
  }

  if (choice !== 'granted') clear();

  document.addEventListener('DOMContentLoaded', function () {
    if (!choice) show(true);
    document.addEventListener('click', function (e) {
      var t = e.target.closest('[data-consent]');
      if (!t) return;
      var want = t.getAttribute('data-consent');
      if (want === 'open') { e.preventDefault(); show(true); return; }
      choose(want === 'granted');
    });
  });
})();
