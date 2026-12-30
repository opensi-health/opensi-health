/* Progressive extras for the new look: every page works without them. */
(function () {
  var root = document.documentElement;
  var each = function (q, f) { Array.prototype.forEach.call(document.querySelectorAll(q), f); };

  /* A part drawn to move plays once, as it comes into view; what goes on and
     on moves only while it is on screen. Only a part marked as waiting is held
     at its start, so a part the live refresh swaps in is simply there. */
  if ('IntersectionObserver' in window && !matchMedia('(prefers-reduced-motion: reduce)').matches) {
    var seen = new IntersectionObserver(function (es) {
      es.forEach(function (e) {
        if (e.isIntersecting && e.target.hasAttribute('data-wait')) {
          e.target.removeAttribute('data-wait');
          e.target.setAttribute('data-seen', '');
        }
        e.target.toggleAttribute('data-in-view', e.isIntersecting);
      });
    }, { threshold: 0.25 });
    var watch = function (fresh) {
      each('[data-reveal]', function (p) {
        if (p.hasAttribute('data-watched')) return;
        p.setAttribute('data-watched', '');
        if (fresh) p.setAttribute('data-wait', '');
        seen.observe(p);
      });
    };
    /* The services drift in two rows; the copies that close each loop are
       hidden from readers and out of the tab order. */
    var drift = function () {
      var stage = document.querySelector('#watched .wall-stage'), ul = stage && stage.querySelector('.wall-of');
      if (!ul || stage.hasAttribute('data-drift') || ul.children.length < 6) return;
      var items = Array.prototype.slice.call(ul.children), half = Math.floor(items.length / 2);
      var copy = function (li) {
        var c = li.cloneNode(true);
        c.setAttribute('aria-hidden', 'true');
        Array.prototype.forEach.call(c.querySelectorAll('a'), function (a) { a.tabIndex = -1; });
        return c;
      };
      items.forEach(function (li) { ul.appendChild(copy(li)); });
      var row = document.createElement('ul'), turned = items.slice(half).concat(items.slice(0, half));
      row.className = 'wall-of row-2';
      row.setAttribute('aria-hidden', 'true');
      turned.concat(turned).forEach(function (li) { row.appendChild(copy(li)); });
      stage.appendChild(row);
      stage.setAttribute('data-drift', '');
      stage.addEventListener('focusout', function () { stage.scrollLeft = 0; });
    };
    /* What moves on and on goes on from where it was when the live refresh
       swaps the page under it, instead of starting again every 30 seconds. */
    var loops = ['.story', '.flow', '.wall-stage'], marks = ['data-wait', 'data-seen', 'data-in-view'], kept = [];
    var runs = function (el) { return el.getAnimations ? el.getAnimations({ subtree: true }) : []; };
    var button = function () { each('[data-pause]', function (b) { b.setAttribute('aria-pressed', root.hasAttribute('data-still')); }); };
    watch(true);
    drift();
    document.addEventListener('htmx:beforeSwap', function () {
      kept = loops.map(function (q) {
        var el = document.querySelector(q);
        return el && { q: q, on: marks.filter(function (m) { return el.hasAttribute(m); }), at: runs(el).map(function (a) { return a.currentTime; }) };
      });
    });
    document.addEventListener('htmx:afterSwap', function () {
      watch(false);
      drift();
      button();
      kept.forEach(function (k) {
        var el = k && document.querySelector(k.q);
        if (!el || el.hasAttribute('data-seen') || el.hasAttribute('data-wait')) return;
        k.on.forEach(function (m) { el.setAttribute(m, ''); });
        var now = runs(el);
        if (now.length === k.at.length) now.forEach(function (a, i) { a.currentTime = k.at[i]; });
      });
    });
    document.addEventListener('click', function (e) {
      if (e.target.closest('[data-pause]')) { root.toggleAttribute('data-still'); button(); }
    });
  }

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
    var box = f.closest('.service-alerts') || f.parentNode;
    box.style.minHeight = box.getBoundingClientRect().height + 'px';
  });

  /* A link to a part that is folded opens it, and so does a choice made in it. */
  function openFold(id) {
    var el = id && document.getElementById(id), all = el && el.closest('.cut') && el.closest('.cut').querySelector('.all input');
    if (all && !all.checked && el !== all) { all.checked = true; el.scrollIntoView(); }
    var d = el && (el.querySelector(':scope > details') || el.closest('details'));
    if (d && el.closest('.fold') && !d.open) { d.open = true; el.scrollIntoView(); }
  }
  function named() { openFold(decodeURIComponent(location.hash.slice(1))); }
  window.addEventListener('hashchange', named); named();
  document.addEventListener('click', function (e) { var a = e.target.closest('a[href^="#"]'); if (a) openFold(a.getAttribute('href').slice(1)); });
  document.addEventListener('htmx:afterSwap', function (e) { var d = e.detail && e.detail.elt && document.querySelector('#ttft.fold > details'); if (d && e.detail.target && e.detail.target.id === 'ttft') d.open = true; });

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

  /* The last word of the home page's headline ("down") takes the one warm
     colour. A highlight, not markup: the words stay one sentence for readers,
     search engines and the wording checks. The live refresh redraws it. */
  function hot() {
    var h = document.querySelector('.first .hero-title'), n = h && h.lastChild;
    if (!n || n.nodeType !== 3 || !window.CSS || !CSS.highlights || typeof Highlight !== 'function') return;
    var at = n.data.trimEnd().lastIndexOf(' ') + 1, r = document.createRange();
    r.setStart(n, at); r.setEnd(n, n.data.trimEnd().length);
    CSS.highlights.set('hot', new Highlight(r));
  }
  hot();
  document.addEventListener('htmx:afterSwap', hot);

  /* The 3D view follows the page's theme. */
  var view = document.querySelector('[data-o3d]'), dark = window.matchMedia('(prefers-color-scheme: dark)');
  if (view) {
    var paint = function () { view.setAttribute('data-theme', root.getAttribute('data-theme') || (dark.matches ? 'dark' : 'light')); };
    document.addEventListener('themechange', paint);
    dark.addEventListener('change', paint);
    paint();
  }

  /* The services list: filter as you type. The list is
     replaced every 30 seconds, so its rows are looked up each time, and the
     groups shown in full stay so. */
  var q = document.getElementById('tools-q');
  var none = document.getElementById('none'), count = document.getElementById('count');
  if (q && none && count) {
    var said = count.textContent;
    /* "mid journey" and "fireflies ai" are found too: spaces and marks do
       not count, as in the search on the server. */
    var bare = function (t) { return t.replace(/[\s.,·_\/-]+/g, ''); };
    var names = function (t, w) { return t.indexOf(w) >= 0 || (bare(w).length > 3 && bare(t).indexOf(bare(w)) >= 0); };
    var filter = function () {
      /* A search the server has answered is not a filter: the page says what
         it found, above the whole list. */
      var w = q.value === q.defaultValue ? '' : q.value.trim().toLowerCase(), on = !!w, n = 0, all = 0;
      q.closest('.dir').classList.toggle('hit', on);
      each('.group', function (g) {
        var k = 0;
        Array.prototype.forEach.call(g.querySelectorAll('.view > li'), function (r) {
          var hit = !w || names(r.getAttribute('data-n'), w);
          r.hidden = !hit; all++;
          if (hit) { k++; n++; }
        });
        var c = g.querySelector('[data-count]');
        g.hidden = !k;
        if (c) {
          if (!('all' in c.dataset)) c.dataset.all = c.textContent;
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
    none.querySelector('button').addEventListener('click', function () { q.value = ''; filter(); q.focus(); });
    var open = [];
    document.addEventListener('htmx:beforeSwap', function () { open = []; each('.all input:checked', function (i) { open.push(i.id); }); });
    document.addEventListener('htmx:afterSwap', function () {
      open.forEach(function (id) { var i = document.getElementById(id); if (i) i.checked = true; });
      filter();
    });
    if (q.value !== q.defaultValue) filter();
  }

  /* "Show all" goes once it is pressed. Pressed by keyboard, the reader is put
     on the first row it brought. */
  var keyed = false;
  document.addEventListener('keydown', function () { keyed = true; }, true);
  document.addEventListener('pointerdown', function () { keyed = false; }, true);
  document.addEventListener('change', function (e) {
    var all = e.target, box = keyed && all.checked && all.matches('.all input') && all.closest('.group, .cut');
    if (!box) return;
    var rows = Array.prototype.slice.call(box.querySelectorAll(':is(.view, .rows, .faq, tbody) > *'));
    var shown = function (r) { return r.getClientRects().length > 0; };
    all.checked = false;
    var before = rows.filter(shown);
    all.checked = true;
    var first = rows.filter(function (r) { return shown(r) && before.indexOf(r) < 0; })[0];
    if (!first) return;
    var to = first.querySelector('a, summary, button');
    if (!to) { to = first; to.tabIndex = -1; }
    to.focus();
  });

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

  /* A password: a button shows it, and on a new one another makes a random
     one, of 20 characters that are not mistaken for each other. It is made
     here, by the browser's own source of chance, and shown to be kept. */
  each('[data-pw-show]', function (b) {
    var i = b.parentNode.querySelector('input'), name = b.closest('.fld').querySelector('label').textContent;
    b.pw = function (on) { i.type = on ? 'text' : 'password'; b.textContent = on ? 'Hide' : 'Show'; b.setAttribute('aria-label', (on ? 'Hide: ' : 'Show: ') + name); };
    b.hidden = false; b.pw(false);
    b.addEventListener('click', function () { b.pw(i.type === 'password'); });
    /* A browser keeps what is sent from a password field, not from a text one. */
    i.form.addEventListener('submit', function () { b.pw(false); });
  });
  each('[data-pw-make]', function (b) {
    if (!window.crypto || !crypto.getRandomValues) return;
    var i = document.getElementById('signin-password'), note = document.getElementById('password-note');
    b.hidden = false;
    b.addEventListener('click', function () {
      var from = 'abcdefghjkmnpqrstuvwxyz23456789', made = '', n = new Uint8Array(1);
      while (made.replace(/-/g, '').length < 20) {
        crypto.getRandomValues(n);
        if (n[0] >= 248) continue;
        made += from[n[0] % 31] + (made.replace(/-/g, '').length % 5 === 4 ? '-' : '');
      }
      i.value = made.replace(/-$/, ''); i.parentNode.querySelector('[data-pw-show]').pw(true);
      i.dispatchEvent(new Event('input', { bubbles: true })); i.dispatchEvent(new Event('change', { bubbles: true }));
      note.textContent = note.getAttribute('data-made'); i.focus(); i.select();
    });
  });
})();
