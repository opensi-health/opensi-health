/* Passkeys: signing in with one, and adding one. The browser asks the device,
   the device answers, and the answer goes to us in an ordinary form. A browser
   without passkeys, or one that can't read our options, shows none of it. */
(function () {
  'use strict';
  var P = window.PublicKeyCredential;
  var form = document.getElementById('passkey-form'), add = document.getElementById('passkey-new');
  if (!P || !navigator.credentials || !window.fetch) return;

  function ask(f) {
    return fetch(f.getAttribute('data-ask'), { headers: { Accept: 'application/json' }, credentials: 'same-origin' }).then(function (r) {
      if (!r.ok) throw new Error('ask');
      return r.json();
    });
  }
  /* The options are good for 15 minutes. They are fetched when the page opens,
     since a press must lead to the device at once, and again after 10. */
  var FRESH = 10 * 60 * 1000;
  function options(f) {
    if (!f.got || Date.now() - f.at > FRESH) {
      var mine = ask(f);
      f.at = Date.now(); f.got = mine;
      mine.catch(function () { if (f.got === mine) f.got = null; });
    }
    return f.got;
  }

  /* What the device answered, in JSON. The key of some password managers can't
     write itself. */
  function text(b) {
    var s = '', a = new Uint8Array(b);
    for (var i = 0; i < a.length; i++) s += String.fromCharCode(a[i]);
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }
  function json(key) {
    try { var j = JSON.stringify(key.toJSON()); if (j) return j; } catch (e) { /* by hand, then */ }
    var r = {}, from = key.response;
    ['clientDataJSON', 'attestationObject', 'authenticatorData', 'signature', 'userHandle'].forEach(function (k) { if (from[k]) r[k] = text(from[k]); });
    if (from.getTransports) r.transports = from.getTransports();
    return JSON.stringify({ id: key.id, rawId: text(key.rawId), type: key.type, response: r, clientExtensionResults: {} });
  }
  function send(f, state, key) {
    f.elements.state.value = state;
    f.elements.answer.value = json(key);
    f.submit();
  }
  /* Somebody who closes the device's window has said no: that is no error. */
  function quiet(e) { return e && (e.name === 'NotAllowedError' || e.name === 'AbortError'); }
  function say(words) {
    var n = document.getElementById('passkey-note');
    if (n) { n.textContent = words; n.hidden = !words; }
  }

  if (add && P.parseCreationOptionsFromJSON) {
    var plus = add.querySelector('[data-passkey]');
    document.getElementById('passkey-none').hidden = true; add.hidden = false;
    options(add).catch(function () { /* asked again at the press */ });
    /* Enter in the name field is the press: the form has nothing to send before the device answers. */
    add.addEventListener('submit', function (e) { e.preventDefault(); plus.click(); });
    plus.addEventListener('click', function () {
      say(''); plus.disabled = true;
      options(add).then(function (o) {
        return navigator.credentials.create({ publicKey: P.parseCreationOptionsFromJSON(o.publicKey) }).then(function (key) { send(add, o.state, key); });
      }).catch(function (e) {
        plus.disabled = false;
        if (e && e.name === 'InvalidStateError') say('This device has a passkey for your account already.');
        else if (!quiet(e)) say('That did not work. Reload the page and try again.');
      });
    });
    window.addEventListener('pageshow', function (e) { if (e.persisted) { plus.disabled = false; add.got = null; } });
  }

  if (!form || !P.parseRequestOptionsFromJSON) return;

  /* While the page is open the email field offers the passkeys of this device
     beside the addresses it knows. busy: the device's own window is open, and
     nothing may take its place. */
  var stop = null, fill = false, busy = false, again = true;
  var spot = document.getElementById('passkey-spot'), use = spot.querySelector('[data-passkey]');
  function offer() {
    if (busy || document.visibilityState !== 'visible') return;
    var ready = options(form);
    if (!fill) { ready.catch(function () { /* asked again at the press */ }); return; }
    if (stop) stop.abort();
    var mine = stop = new AbortController();
    ready.then(function (o) {
      if (mine.signal.aborted) return;
      return navigator.credentials.get({ publicKey: P.parseRequestOptionsFromJSON(o.publicKey), mediation: 'conditional', signal: mine.signal })
        .then(function (key) { if (key) send(form, o.state, key); });
    }).catch(function (e) {
      /* One was picked and then not confirmed: the field offers them once more. */
      if (e && e.name === 'NotAllowedError' && again && mine === stop) { again = false; offer(); }
    });
  }
  function stale() { if (form.at && Date.now() - form.at > FRESH) offer(); }

  offer();
  if (P.isConditionalMediationAvailable) P.isConditionalMediationAvailable().then(function (yes) { fill = yes; if (yes) offer(); }).catch(function () { /* the button is there */ });
  document.addEventListener('visibilitychange', function () { if (!form.at) offer(); else stale(); });
  setInterval(stale, 60 * 1000);

  spot.hidden = false;
  use.addEventListener('click', function () {
    if (busy) return;
    busy = true; use.disabled = true;
    if (stop) { stop.abort(); stop = null; }
    say('');
    options(form).then(function (o) {
      return navigator.credentials.get({ publicKey: P.parseRequestOptionsFromJSON(o.publicKey) }).then(function (key) { send(form, o.state, key); });
    }).catch(function (e) {
      busy = false; use.disabled = false; again = true;
      if (!quiet(e)) say('That did not work. Try again, or sign in another way.');
      offer();
    });
  });
  window.addEventListener('pageshow', function (e) { if (e.persisted) { busy = false; use.disabled = false; form.got = null; offer(); } });
})();
