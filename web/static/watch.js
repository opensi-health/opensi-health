/* The box on the first screen: an address in, the answer out in the same
 * place, then one question. The building in the picture says the same.
 *
 * The form's own page (/watch) answers in JSON when it is asked to
 * (watchAnswer in internal/account/watchpage.go). With any other answer, or no
 * script, the form goes to that page, which does the same in its own steps.
 */
(function () {
  'use strict';

  var box = document.getElementById('watch');
  if (!box || !window.fetch) return;
  var one = function (q) { return box.querySelector(q); };
  var form = one('.watch-form'), input = document.getElementById('watch-url'), note = document.getElementById('watch-note');
  var button = form.querySelector('button'), mail = one('.tell-mail'), code = one('.tell-code'), app = '';

  function city(state) { document.dispatchEvent(new CustomEvent('opensi:mine', { detail: { name: app, state: state } })); }
  function at(name) {
    Array.prototype.forEach.call(box.querySelectorAll('[data-at]'), function (d) { d.hidden = d.getAttribute('data-at') !== name; });
  }
  /* For the question box, where that one took the address (static/ask.js). */
  function heard(d) { document.dispatchEvent(new CustomEvent('opensi:watch', { detail: d })); }
  function busy(on) { heard({ busy: on, name: app }); form.classList.toggle('busy', on); button.disabled = on; button.textContent = on ? 'Checking' : 'Watch'; }
  function say(el, name, rest) {
    el.textContent = ''; var b = document.createElement('b'); b.textContent = name; el.appendChild(b); el.appendChild(document.createTextNode(rest));
  }
  function took(ms) { return ms < 950 ? '0.' + Math.max(1, Math.round(ms / 100)) + ' seconds' : ms < 1050 ? '1 second' : (ms / 1000).toFixed(1) + ' seconds'; }
  function post(f, accept) {
    return fetch(f.getAttribute('action'), { method: 'POST', body: new URLSearchParams(new FormData(f)), headers: { Accept: accept }, credentials: 'same-origin' });
  }

  form.addEventListener('submit', function (e) {
    e.preventDefault();
    if (button.disabled) return;
    app = input.value.trim().replace(/^https?:\/\//i, '').replace(/[\/?#].*$/, '').slice(0, 80);
    note.textContent = '';
    // For the sentence that /ai gives to say to an assistant.
    try { sessionStorage.setItem('opensi-address', input.value); } catch (x) { /* private window */ }
    var asked = post(form, 'application/json').then(function (r) { return r.json(); });
    busy(true); city('wait');
    Promise.all([asked, new Promise(function (r) { setTimeout(r, 900); })]).then(function (all) {
      var a = all[0];
      if (a.go) { location.href = a.go; return; }
      busy(false);
      if (a.error) { note.textContent = a.error; heard({ error: a.error }); city(''); input.focus(); return; }
      if (!a.name) throw 0;
      app = a.name;
      one('[data-glyph="up"]').hidden = !a.up; one('[data-glyph="down"]').hidden = a.up;
      say(one('[data-answer]'), app, a.up ? ' is up. It answered in ' + took(a.ms) + '.' : ' is down. ' + a.why);
      one('.where').textContent = 'Where should we tell you ' + (a.up ? 'if it breaks?' : 'when it’s back?');
      var g = one('[data-google]');
      if (mail) mail.elements.next.value = a.next;
      if (g) g.href = '/auth/google?next=' + encodeURIComponent(a.next);
      at('tell'); city(a.up ? 'up' : 'down'); one('.answer').focus({ preventScroll: true });
      box.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
    }).catch(function () { busy(false); form.submit(); });
  });

  /* The link or the code in the mail is what starts the watching. */
  if (mail) mail.addEventListener('submit', function (e) {
    e.preventDefault();
    var b = mail.querySelector('button'), to = mail.elements.email.value; b.disabled = true;
    post(mail, 'text/html').then(function (r) {
      b.disabled = false;
      if (!r.ok) throw 0;
      say(one('[data-done]'), 'Open the link we sent to ' + to, ', or type its code here.');
      code.elements.email.value = to; code.elements.next.value = mail.elements.next.value;
      at('done'); one('[data-at="done"] .answer').focus({ preventScroll: true }); wait();
    }).catch(function () { b.disabled = false; mail.submit(); });
  });
  one('[data-again]').addEventListener('click', function () { at('ask'); city(''); input.focus(); input.select(); heard({ again: true }); });

  /* The link opened in another tab, or an AI app that was just connected, adds
     the project from there. The page sees it by itself: only what is newer
     than its question counts, for whoever is signed in in this browser. */
  var since = 0;
  function wait() {
    if (since) return;
    since = Date.now(); setTimeout(look, 4000);
  }
  function look() {
    if (Date.now() - since > 20 * 60 * 1000) return;
    if (document.hidden) { setTimeout(look, 2000); return; }
    fetch(box.getAttribute('data-state'), { headers: { Accept: 'application/json' }, credentials: 'same-origin' })
      .then(function (r) { return r.ok ? r.json() : {}; }).catch(function () { return {}; }).then(function (s) {
        if (!s.watching || s.watching_s > (Date.now() - since) / 1000 + 5) { setTimeout(look, 4000); return; }
        app = s.watching; say(one('[data-done]'), 'We’re watching ' + app + '.', ' ' + s.says);
        code.hidden = true; at('done'); city('up');
      });
  }
  document.addEventListener('opensi:asked', wait);
})();
