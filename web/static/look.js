/* Progressive extras for the new look: every page works without them. */
(function () {
  var root = document.documentElement;
  var each = function (q, f) { Array.prototype.forEach.call(document.querySelectorAll(q), f); };

  /* "/" goes to the search box, the page's own before the header's. */
  document.addEventListener('keydown', function (e) {
    if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey || /INPUT|TEXTAREA|SELECT/.test(document.activeElement.tagName)) return;
    var seen = function (i) { return i.offsetParent; }, find = Array.prototype.find;
    var box = find.call(document.querySelectorAll('main [data-find]'), seen) || find.call(document.querySelectorAll('[data-find]'), seen);
    if (box) { e.preventDefault(); box.focus(); }
  });

  /* One menu at a time; Escape or a press outside closes it. */
  function close(but) { each('details.more[open]', function (d) { if (d !== but) d.open = false; }); }
  document.addEventListener('click', function (e) {
    var d = e.target.closest('details.more');
    close(d && e.target !== d && !e.target.closest('a') ? d : null);
  });
  document.addEventListener('keydown', function (e) {
    var d = e.key === 'Escape' && document.querySelector('details.more[open]');
    if (d) { d.open = false; d.querySelector('summary').focus(); }
  });

  /* The answer to an alerts form takes less room than the form did: its box
     keeps its height, so nothing under it moves. */
  document.addEventListener('htmx:beforeSwap', function (e) {
    var f = e.detail && e.detail.target;
    if (!f || !f.matches || !f.matches('.grow-form > form')) return;
    var box = f.closest('.service-alerts, #hero-alerts') || f.parentNode;
    box.style.minHeight = box.getBoundingClientRect().height + 'px';
  });

  /* Theme: the device's, or the one picked here. theme.js sets it before the page draws. */
  function show() {
    var t = root.getAttribute('data-theme') || 'auto';
    each('.themes button', function (b) { b.setAttribute('aria-pressed', String(b.value === t)); });
  }
  each('.themes', function (g) { g.hidden = false; });
  document.addEventListener('click', function (e) {
    var b = e.target.closest('.themes button');
    if (!b) return;
    if (b.value === 'auto') root.removeAttribute('data-theme'); else root.setAttribute('data-theme', b.value);
    try { if (b.value === 'auto') localStorage.removeItem('theme'); else localStorage.setItem('theme', b.value); } catch (err) {}
    show();
    document.dispatchEvent(new Event('themechange'));
  });
  show();

  /* The 3D view follows the page's theme. */
  var view = document.querySelector('[data-o3d]'), dark = window.matchMedia('(prefers-color-scheme: dark)');
  if (view) {
    var paint = function () { view.setAttribute('data-theme', root.getAttribute('data-theme') || (dark.matches ? 'dark' : 'light')); };
    document.addEventListener('themechange', paint);
    dark.addEventListener('change', paint);
    paint();
  }

  /* The services list: filter as you type, and problems only. The list is
     replaced every 30 seconds, so its rows are looked up each time, and the
     groups shown in full stay so. */
  var q = document.getElementById('tools-q'), bad = document.getElementById('bad');
  var none = document.getElementById('none'), count = document.getElementById('count');
  if (q && bad && none && count) {
    var said = count.textContent;
    /* "mid journey" and "fireflies ai" are found too: spaces and marks do
       not count, as in the search on the server. */
    var bare = function (t) { return t.replace(/[\s.,·_\/-]+/g, ''); };
    var names = function (t, w) { return t.indexOf(w) >= 0 || (bare(w).length > 3 && bare(t).indexOf(bare(w)) >= 0); };
    var filter = function () {
      /* A search the server has answered is not a filter: the page says what
         it found, above the whole list. */
      var w = q.value === q.defaultValue ? '' : q.value.trim().toLowerCase(), on = !!w || bad.checked, n = 0, all = 0;
      q.closest('.dir').classList.toggle('hit', on);
      each('.group', function (g) {
        var k = 0;
        Array.prototype.forEach.call(g.querySelectorAll('.view > li'), function (r) {
          var hit = (!w || names(r.getAttribute('data-n'), w)) && (!bad.checked || r.hasAttribute('data-bad'));
          r.hidden = !hit; all++;
          if (hit) { k++; n++; }
        });
        var c = g.querySelector('[data-count]');
        g.hidden = !k;
        if (c) {
          if (!c.dataset.all) c.dataset.all = c.textContent;
          c.textContent = on ? k + ' shown' : c.dataset.all;
        }
      });
      /* Services with no status source have no row. A line says so, once
         enough is typed to mean one, or when no row is left. */
      var soon = 0;
      each('[data-soon]', function (l) {
        var hit = (w.length > 2 || (!!w && !n)) && names(l.getAttribute('data-soon'), w);
        l.hidden = !hit;
        if (hit) soon++;
      });
      none.hidden = n > 0 || soon > 0;
      count.textContent = on ? n + ' of ' + all + ' services' : said;
    };
    each('[data-js]', function (e) { e.hidden = false; });
    q.addEventListener('input', filter);
    bad.addEventListener('change', filter);
    none.querySelector('button').addEventListener('click', function () { q.value = ''; bad.checked = false; filter(); q.focus(); });
    var open = [];
    document.addEventListener('htmx:beforeSwap', function () { open = []; each('.all input:checked', function (i) { open.push(i.id); }); });
    document.addEventListener('htmx:afterSwap', function () {
      open.forEach(function (id) { var i = document.getElementById(id); if (i) i.checked = true; });
      filter();
    });
    if (q.value !== q.defaultValue || bad.checked) filter();
  }

  /* A link to something inside a folded box opens the box. */
  function unfold() {
    var t = location.hash.length > 1 && document.getElementById(location.hash.slice(1)), d = t && t.closest('details');
    if (d && !d.open) { d.open = true; t.scrollIntoView(); }
  }
  window.addEventListener('hashchange', unfold); unfold();
  /* The same link a second time changes no hash. */
  document.addEventListener('click', function (e) { if (e.target.closest && e.target.closest('a[href*="#"]')) setTimeout(unfold); });

  /* A form that takes a few seconds says so on its button. The address typed
     to have a website watched stays in this tab, for the sentence that
     /ai gives to say to an assistant. */
  each('form[data-busy]', function (f) {
    var b = f.querySelector('button[type="submit"]'), was = b.textContent, a = f.querySelector('[name="address"]');
    f.addEventListener('submit', function () {
      if (a) try { sessionStorage.setItem('opensi-address', a.value); } catch (e) { /* private window */ }
      b.textContent = f.getAttribute('data-busy');
      setTimeout(function () { b.disabled = true; }, 0);
    });
    window.addEventListener('pageshow', function () { b.disabled = false; b.textContent = was; });
  });
})();
