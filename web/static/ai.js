/* Connect your AI. One press on an app opens it with our address filled in and
   copies what to say to it; this tab goes on to that app's page, which says so
   when the app is connected and when the project is watched. Without a script
   each app's link leads to its page, and the same buttons are there.

   Kept in this browser only: the app picked last, and the address typed on
   /watch, which is put into the sentence. Neither is ever sent. */
(function () {
  'use strict';
  var get = function (s, k) { try { return s.getItem(k) || ''; } catch (e) { return ''; } };
  var set = function (s, k, v) { try { s.setItem(k, v); } catch (e) { /* private window */ } };
  var id = function (x) { return document.getElementById(x); };

  function sentence(plain) {
    var a = get(sessionStorage, 'opensi-address').trim().replace(/^https?:\/\//i, '').slice(0, 200);
    return a && /^[^\s"<>]+\.[^\s"<>]+$/.test(a) ? plain.replace('my app', a) : plain;
  }
  function copy(text) {
    return navigator.clipboard ? navigator.clipboard.writeText(text).then(function () { return true; }, function () { return false; }) : Promise.resolve(false);
  }
  /* A link of an app on this computer has a scheme of its own: it opens the
     app and leaves the page where it is. */
  function open(link) {
    var a = document.createElement('a');
    a.href = link; a.rel = 'noopener';
    if (/^https:/.test(link)) a.target = '_blank';
    document.body.appendChild(a); a.click(); a.remove();
  }

  var list = id('ai-apps');
  if (list) {
    var last = list.querySelector('[data-ai="' + get(localStorage, 'opensi-ai').replace(/[^a-z-]/g, '') + '"]');
    if (last) {
      last.querySelector('small').textContent += ', picked last time';
      var top = list.querySelector('ul'); top.insertBefore(last.closest('li'), top.firstElementChild);
    }
    var phone = window.matchMedia('(pointer: coarse) and (max-width: 759px)');
    list.addEventListener('click', function (e) {
      var a = e.target.closest('[data-ai]');
      if (!a || e.ctrlKey || e.metaKey || e.shiftKey) return;
      set(localStorage, 'opensi-ai', a.getAttribute('data-ai'));
      var link = a.getAttribute('data-open');
      if (!link || (phone.matches && !/^https:/.test(link))) return;
      e.preventDefault();
      open(link);
      copy(sentence(list.getAttribute('data-sentence'))).then(function (ok) {
        setTimeout(function () { location.href = a.getAttribute('href') + (ok ? '#say' : ''); }, 300);
      });
    });
  }

  var app = id('ai-app');
  if (!app) return;
  set(localStorage, 'opensi-ai', app.getAttribute('data-ai'));

  var line = id('ai-sentence'), button = id('ai-copy'), said = sentence(line.textContent);
  line.textContent = said; button.setAttribute('data-copy', said);
  if (location.hash === '#say') id('ai-copied').hidden = false;
  app.addEventListener('click', function (e) {
    if (!e.target.closest('[data-open]')) return;
    copy(said).then(function (ok) { id('ai-copied').hidden = !ok; });
  });

  /* What this page waits for. The answer is about whoever is signed in in
     this browser, and empty for anybody else. Only what is newer than the page
     counts, by the server's own clock. */
  var box = id('ai-state');
  if (!box) return;
  var began = Date.now(), done = false;
  function show(title, text) {
    var first = box.hidden;
    box.hidden = false; id('ai-state-title').textContent = title; id('ai-state-text').textContent = text;
    if (first) box.scrollIntoView({ block: 'center' });
  }
  function look() {
    if (done || Date.now() - began > 20 * 60 * 1000) return;
    if (document.hidden) { setTimeout(look, 2000); return; }
    fetch(box.getAttribute('data-state'), { headers: { Accept: 'application/json' }, credentials: 'same-origin' })
      .then(function (r) { return r.ok ? r.json() : {}; }, function () { return {}; })
      .then(function (s) {
        var age = (Date.now() - began) / 1000 + 5;
        if (s.watching && s.watching_s <= age) {
          done = true;
          show('We’re watching ' + s.watching, s.says);
        } else if (s.app && s.app_s <= age) {
          show('Connected to ' + s.app, 'Now say the sentence above.');
        }
        setTimeout(look, 4000);
      });
  }
  setTimeout(look, 4000);
})();
