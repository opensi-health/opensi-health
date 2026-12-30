/* "Get started" and the page that sets up alerts without an account. The
   example of an alert follows what is picked; "Alert me" turns an alert on in
   place, so that several can be pressed one after another; and the card in the
   corner opens, gets small and shows another step. Without this file all of it
   works by loading a page. */
(function () {
  var gx = document.getElementById('gx');
  var picks = document.getElementById('picks');

  function part(name) { return gx.querySelector('[data-gx="' + name + '"]'); }

  function show(e) {
    gx.setAttribute('data-slug', e.slug);
    part('title').textContent = e.title;
    part('text').textContent = e.text;
    part('from').textContent = e.from || '';
    part('from').hidden = !e.from;
    var label = part('label'), line = part('line');
    label.textContent = e.label;
    label.hidden = !e.label;
    part('dot').className = 'gx-dot ' + e.level;
    line.textContent = '';
    (e.line || []).forEach(function (m) {
      var li = document.createElement('li'), at = document.createElement('b'), what = document.createElement('span');
      at.textContent = m.at;
      what.textContent = m.what;
      li.appendChild(at);
      li.appendChild(what);
      line.appendChild(li);
    });
    line.hidden = !line.children.length;
    /* The card drops in again: a copy of a node starts its animation anew. */
    var card = gx.querySelector('.gx-card');
    card.parentNode.replaceChild(card.cloneNode(true), card);
  }

  var known = {}, wanted = '';
  function example(slug) {
    if (!gx || !slug || slug === gx.getAttribute('data-slug')) return;
    wanted = slug;
    if (known[slug]) return show(known[slug]);
    fetch('/alerts/example?service=' + encodeURIComponent(slug), { credentials: 'same-origin' })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (found) {
        if (!found) return;
        known[slug] = found;
        if (wanted === slug) show(found);
      }, function () {});
  }

  if (!window.fetch || !window.URLSearchParams) return;

  if (gx && picks) {
    picks.addEventListener('change', function (e) {
      var i = e.target;
      if (i.name !== 'service') return;
      /* A tick taken off goes back to one that is still picked. */
      var on = i.checked ? i : picks.querySelector('input[name=service]:checked');
      if (on) example(on.value);
    });
  }

  function send(form) {
    return fetch(form.getAttribute('action'), { method: 'POST', credentials: 'same-origin', keepalive: true, body: new URLSearchParams(new FormData(form)) });
  }

  /* Both of these listen first (true), so that ui.js leaves their buttons be.
     "Alert me": the row and the card change, the list stays. Once the plan is
     full the overview is about their own services: it is loaded anew. */
  document.addEventListener('submit', function (e) {
    var form = e.target;
    if (!form.matches('[data-alert]')) return;
    e.preventDefault();
    var button = form.querySelector('button'), row = form.closest('li'), slug = row.getAttribute('data-slug');
    if (button.getAttribute('aria-busy') === 'true') return;
    button.setAttribute('aria-busy', 'true');
    send(form).then(function (r) {
      if (!r.ok) throw r;
      return r.text().then(function (text) {
        var page = new DOMParser().parseFromString(text, 'text/html');
        var now = page.querySelector('#popular li[data-slug="' + slug + '"] .gp-do');
        if (!now) return location.assign(r.url);
        form.parentNode.replaceWith(now);
        now.tabIndex = -1;
        now.focus({ preventScroll: true });
        turn(page.getElementById('guide'));
        example(slug);
      });
    }).catch(function () { form.submit(); });
  }, true);

  /* ---- the card ---- */
  /* The widths at which the card is open to begin with (guide.css). */
  function wide(card) { return window.matchMedia(card.matches('.beside') ? '(min-width: 1240px) and (min-height: 640px)' : '(min-width: 1440px) and (min-height: 640px)').matches; }

  function turn(next) {
    var card = document.getElementById('guide');
    if (!card) return;
    if (!next) return card.remove();
    ['open', 'beside'].forEach(function (c) { next.classList.toggle(c, card.classList.contains(c)); });
    next.classList.add('moved');
    card.replaceWith(next);
    ready(next);
  }

  function ready(card) {
    card.querySelectorAll('[data-script]').forEach(function (b) { b.hidden = false; });
  }

  function step(card) { return card.querySelector('.gw-step:not([hidden])'); }

  document.addEventListener('submit', function (e) {
    var form = e.target, card = form.closest('.gw');
    if (!card) return;
    var opens = form.matches('.gw-turn');
    if (!opens && !form.matches('.gw-less, .gw-x')) return;
    e.preventDefault();
    if (form.matches('.gw-x')) { form.elements.step.value = step(card).getAttribute('data-step'); send(form); return card.remove(); }
    /* On a small screen it is one line on every page anyway: nothing to
       remember. */
    if (wide(card)) { send(form); card.classList.toggle('small', !opens); }
    else card.classList.toggle('open', opens);
    card.querySelector('.gw-bar').setAttribute('aria-expanded', String(opens));
    card.querySelector(opens ? '.gw-less button' : '.gw-bar').focus({ preventScroll: true });
  }, true);

  document.addEventListener('keydown', function (e) {
    var card = e.key === 'Escape' && document.querySelector('.gw.open');
    if (card) card.querySelector('.gw-less button').click();
  });

  document.addEventListener('click', function (e) {
    var card = e.target.closest && e.target.closest('.gw');
    if (!card) return;
    if (e.target.closest('.gw-later')) {
      var all = [].slice.call(card.querySelectorAll('.gw-step')), at = all.indexOf(step(card)), next = all[(at + 1) % all.length];
      card.classList.add('moved');
      all.forEach(function (s) { s.hidden = s !== next; });
      card.querySelectorAll('.gw-dots i:not(.done)').forEach(function (i) { i.className = i.getAttribute('data-key') === next.getAttribute('data-step') ? 'on' : ''; });
      card.querySelector('.gw-w small').textContent = next.querySelector('h2').textContent;
      return;
    }
    var in_ = e.target.closest('.gw-acts .bt');
    if (!in_) return;
    fetch('/app/start/began', { method: 'POST', credentials: 'same-origin', keepalive: true,
      body: new URLSearchParams({ csrf: card.getAttribute('data-csrf'), step: step(card).getAttribute('data-step') }) }).catch(function () {});
    /* It leads somewhere on this page: a phone shows that, not the card. */
    if (in_.hash && in_.pathname === location.pathname) card.classList.remove('open');
  });
})();
