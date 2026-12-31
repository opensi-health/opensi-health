/* Progressive enhancement only: every page works without this.
   A file, not an inline script: the Content-Security-Policy allows scripts by
   where they come from (internal/web/csp.go), and nothing inline. */
/* What only works with a script is shown by one. */
document.querySelectorAll('[data-script]').forEach(function (e) { e.hidden = false; });
document.addEventListener('click', function (e) {
  var b = e.target.closest('[data-copy]');
  if (!b) return;
  var done = b.getAttribute('data-done') || 'Copied';
  /* Only a write that happened is called done. A refused one says so, and
     marks the text just before the button, if it is there, to copy by hand. */
  var refused = function () {
    var shown = b.previousElementSibling;
    b.textContent = 'Couldn’t copy';
    if (shown && /^(PRE|CODE)$/.test(shown.tagName)) getSelection().selectAllChildren(shown);
  };
  /* An empty data-copy copies the text just before the button: a secret
     shown once is in the page once. */
  var text = b.getAttribute('data-copy') || (b.previousElementSibling ? b.previousElementSibling.textContent : '');
  try { navigator.clipboard.writeText(text).then(function () { b.textContent = done; }, refused); } catch (err) { refused(); }
});

/* The live refresh replaces a block of the page every 30 seconds. What the
   visitor typed into a field of that block, and a disclosure they opened in
   it, are put back afterwards. Fields and disclosures are found by their id. */
var kept = null;
document.addEventListener('htmx:beforeSwap', function (e) {
  var t = e.detail && e.detail.target;
  if (!t || !t.querySelectorAll) return;
  kept = { open: [], typed: {} };
  /* A fold has no id of its own: its section has one. */
  t.querySelectorAll('details[id], .fold[id] > details').forEach(function (d) { if (d.open) kept.open.push(d.id ? '#' + d.id : '#' + d.parentElement.id + ' > details'); });
  t.querySelectorAll('input[id]').forEach(function (i) { if (i.type !== 'hidden' && i.value) kept.typed[i.id] = i.value; });
});
document.addEventListener('htmx:afterSwap', function () {
  document.querySelectorAll('[data-script]').forEach(function (e) { e.hidden = false; });
  if (!kept) return;
  kept.open.forEach(function (at) { var d = document.querySelector(at); if (d && d.tagName === 'DETAILS') d.open = true; });
  Object.keys(kept.typed).forEach(function (id) { var i = document.getElementById(id); if (i && i.tagName === 'INPUT' && !i.value) i.value = kept.typed[id]; });
  kept = null;
});

/* A tab that was open when a new version went live holds the old styles and
   scripts, and the timed refresh would put the new page's markup under them.
   Each of our files carries its hash (?v=), so a refresh whose file of the same
   name has another hash comes from another version. The page then loads again,
   where it was. With something typed, or a form in use, nothing is lost: only
   the styles are changed for the new ones, and the page loads again later. */
var filesOf = function (doc) {
  var out = {};
  doc.querySelectorAll('link[rel="stylesheet"][href*="/static/"], script[src*="/static/"]').forEach(function (f) {
    var at = (f.getAttribute('href') || f.getAttribute('src')).split('?v=');
    if (at[1]) out[at[0]] = { el: f, v: at[1] };
  });
  return out;
};
var loadedFiles = filesOf(document);
var busyHere = function () {
  if (document.querySelector('dialog[open]')) return true;
  var at = document.activeElement;
  if (at && /^(INPUT|TEXTAREA|SELECT)$/.test(at.tagName)) return true;
  return Array.prototype.some.call(document.querySelectorAll('input, textarea'), function (i) {
    return !/^(hidden|submit|button|checkbox|radio)$/.test(i.type) && i.value !== i.defaultValue;
  });
};
document.addEventListener('htmx:beforeSwap', function (e) {
  var d = e.detail, elt = d && d.requestConfig && d.requestConfig.elt;
  if (!d || !d.xhr || d.xhr.status !== 200 || !elt || !elt.getAttribute) return;
  /* Only the timed refresh: what a visitor asked for is never replaced. */
  if ((elt.getAttribute('hx-trigger') || '').indexOf('every ') !== 0) return;
  var next = filesOf(new DOMParser().parseFromString(d.xhr.responseText, 'text/html'));
  var old = Object.keys(next).filter(function (n) { return loadedFiles[n] && loadedFiles[n].v !== next[n].v; });
  if (!old.length) return;
  if (!busyHere()) { d.shouldSwap = false; location.reload(); return; }
  old.forEach(function (n) {
    var el = loadedFiles[n].el, href = n + '?v=' + next[n].v;
    if (el.tagName === 'LINK' && el.getAttribute('href') !== href) el.setAttribute('href', href);
  });
});

/* Somebody is here: they moved, scrolled, touched or typed. That is told to
   our own server once for each page, and nothing else is: it counts visits by
   people (/privacy#usage). A browser driven by a program says so and
   tells nothing, and neither does a page where a password is typed. Pressing
   or turning the city is told as well: that asks nothing of the server. */
(function () {
  if (navigator.webdriver || !window.fetch || /^\/(human|admin)(\/|$)/.test(location.pathname) || document.querySelector('input[type=password]')) return;
  var on = ['pointermove', 'pointerdown', 'touchstart', 'keydown', 'wheel'], city = document.getElementById('city');
  function tell(what) { fetch('/here', { method: 'POST', body: what, keepalive: true }).catch(function () {}); }
  function here(e) {
    if (!e.isTrusted) return;
    on.forEach(function (n) { document.removeEventListener(n, here, true); });
    tell('');
  }
  on.forEach(function (n) { document.addEventListener(n, here, { capture: true, passive: true }); });
  if (city && location.pathname === '/') city.addEventListener('pointerdown', function () { tell('city'); }, { once: true });
})();

/* A tooltip stays whole: inside the window, under the header, and inside any
   box around it that cuts what leaves it. The stylesheet centres it above its
   element; this moves it: --tip-x is where its left edge goes, measured from
   the element's, --tip-max the room there is, and tip-under opens it below
   when there is no room above. */
function placeTip(e) {
  var el = e.target && e.target.closest && e.target.closest('[data-tip]');
  if (!el) return;
  var r = el.getBoundingClientRect(), head = document.querySelector('header'), sticks = head && /sticky|fixed/.test(getComputedStyle(head).position);
  var left = 0, right = document.documentElement.clientWidth, top = sticks ? Math.max(head.getBoundingClientRect().bottom, 0) : 0;
  for (var box = el.parentElement; box && box !== document.body; box = box.parentElement) {
    if (getComputedStyle(box).overflow === 'visible') continue;
    var c = box.getBoundingClientRect();
    left = Math.max(left, c.left + box.clientLeft); right = Math.min(right, c.left + box.clientLeft + box.clientWidth); top = Math.max(top, c.top + box.clientTop);
  }
  left += 4; right -= 4;
  el.classList.remove('tip-under');
  el.style.setProperty('--tip-max', Math.max(right - left, 0) + 'px');
  el.style.setProperty('--tip-t', 'none');
  el.style.setProperty('--tip-x', '0px');
  /* The box is there to measure once the pointer is on the element. Before
     that, the widest it can be keeps it inside. */
  var tip = getComputedStyle(el, '::after'), w = parseFloat(tip.width) || 320, h = parseFloat(tip.height) || 0;
  var from = r.left + el.clientLeft, want = r.left + r.width / 2 - w / 2;
  el.style.setProperty('--tip-x', (Math.max(left, Math.min(want, right - w)) - from) + 'px');
  if (r.top - 8 - h < top) el.classList.add('tip-under');
}
document.addEventListener('mouseover', placeTip);
document.addEventListener('focusin', placeTip);
/* The live region refetches the whole page every 30 seconds. A tab the
   visitor cannot see does not need it: a background tab was asking for over
   100 KB twice a minute, for nobody. The poll is dropped while the tab is
   hidden and one refresh is asked for the moment it comes back, so what the
   visitor sees on returning is current.

   A filter on hx-trigger ("every 30s [condition]") would be the shorter way,
   but htmx compiles it with the Function constructor and this site's
   Content-Security-Policy has no unsafe-eval. This does the same from a file
   the policy already allows. */
document.addEventListener('htmx:beforeRequest', function (e) {
  if (!document.hidden) return;
  var elt = e.detail && e.detail.elt;
  if (!elt || !elt.getAttribute) return;
  /* Only the timed refresh. A click, a form or anything the visitor asked
     for is never cancelled. */
  if ((elt.getAttribute('hx-trigger') || '').indexOf('every ') === 0) e.preventDefault();
});
document.addEventListener('visibilitychange', function () {
  if (document.hidden) return;
  document.querySelectorAll('[hx-trigger^="every "]').forEach(function (elt) {
    elt.dispatchEvent(new CustomEvent('live-refresh'));
  });
});

/* The provider search box. The page carries the list of providers
   (partials.html, "provider-options"); this shows the ones that match what
   the visitor typed, under the box, in the site's own style. A choice fills
   the box and sends the form, which is what typing the name and pressing
   Enter already did. Without this file the box keeps the browser's own list. */
document.querySelectorAll('.combo').forEach(function (box) {
  var input = box.querySelector('input');
  var list = box.querySelector('[role="listbox"]');
  if (!input || !list) return;
  var items = Array.prototype.slice.call(list.children);
  var active = -1;
  input.removeAttribute('list');
  input.setAttribute('role', 'combobox');
  input.setAttribute('aria-autocomplete', 'list');
  input.setAttribute('aria-controls', list.id);
  input.setAttribute('aria-expanded', 'false');
  function shown() { return items.filter(function (li) { return !li.hidden; }); }
  function clear() {
    items.forEach(function (li) { li.setAttribute('aria-selected', 'false'); });
    active = -1;
  }
  function mark(i) {
    var s = shown();
    clear();
    if (!s.length) return;
    active = (i + s.length) % s.length;
    s[active].setAttribute('aria-selected', 'true');
    s[active].scrollIntoView({ block: 'nearest' });
  }
  function close() {
    list.hidden = true;
    input.setAttribute('aria-expanded', 'false');
    clear();
  }
  function open() {
    var q = input.value.trim().toLowerCase();
    var n = 0;
    items.forEach(function (li) {
      var hit = !q || li.getAttribute('data-name').toLowerCase().indexOf(q) >= 0;
      li.hidden = !hit;
      if (hit) n++;
    });
    clear();
    list.hidden = n === 0;
    input.setAttribute('aria-expanded', String(n > 0));
  }
  function pick(li) {
    input.value = li.getAttribute('data-value');
    close();
    if (input.form.requestSubmit) input.form.requestSubmit(); else input.form.submit();
  }
  input.addEventListener('focus', open);
  input.addEventListener('input', open);
  input.addEventListener('blur', close);
  input.addEventListener('keydown', function (e) {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (list.hidden) open();
      mark(e.key === 'ArrowDown' ? active + 1 : (active < 0 ? -1 : active - 1));
    } else if (e.key === 'Enter' && active >= 0 && !list.hidden) {
      e.preventDefault();
      pick(shown()[active]);
    } else if (e.key === 'Escape') {
      close();
    }
  });
  /* mousedown, not click: a click comes after the blur that closes the list. */
  list.addEventListener('mousedown', function (e) {
    e.preventDefault();
    var li = e.target.closest('li');
    if (li) pick(li);
  });
});

/* The signed-in pages. Everything here only helps: the pages work without it. */
(function () {
  if (!document.body.classList.contains('app')) return;

  /* The dashboard was one page with a section per #anchor. An old link to
     /app#keys goes to the page that section became. */
  var old = { alerts: '/app/alerts', channels: '/app/channels', probes: '/app/checks', checks: '/app/checks', keys: '/app/keys',
    billing: '/app/billing', team: '/app/settings?tab=team', activity: '/app/settings?tab=activity', sla: '/app' };
  if (location.pathname === '/app' && old[location.hash.slice(1)]) { location.replace(old[location.hash.slice(1)]); return; }

  /* A notice comes as ?msg=…; once shown, the address loses it, so a reload
     does not show it again. */
  if (/[?&]msg=/.test(location.search) && history.replaceState) {
    var rest = location.search.slice(1).split('&').filter(function (kv) { var k = kv.split('=')[0]; return k !== 'msg' && k !== 'n' && k !== 'undo'; }).join('&');
    history.replaceState(null, '', location.pathname + (rest ? '?' + rest : '') + location.hash);
  }

  /* A short screen shows only part of the menu: the page's own item is in it. */
  (function () {
    var side = document.querySelector('.side'), on = side && side.querySelector('[aria-current=page]');
    if (!on) return;
    var s = side.getBoundingClientRect(), r = on.getBoundingClientRect();
    /* The menu's own scroll, not the page's. */
    if (r.bottom > s.bottom - 8) side.scrollTop += r.bottom - s.bottom + 8;
  })();

  /* A side panel or the phone's menu is open while the address names it.
     Escape closes it, and opening one puts the cursor in its first field. */
  function openPanel() {
    var t = location.hash && document.getElementById(location.hash.slice(1));
    return t && (t.classList.contains('panel') || t.id === 'menu') ? t : null;
  }
  /* A panel the server opened has .open and no name in the address. */
  function focusPanel() {
    var p = openPanel() || document.querySelector('.panel.open');
    if (!p) return;
    /* What the page itself put the cursor on stays: an error, "Cancel". */
    if (p.contains(document.activeElement)) return;
    /* The browser may not have got to that yet. */
    var own = p.querySelector('[autofocus]');
    if (own) { own.focus({ preventScroll: true }); return; }
    /* A dropdown's own search box and its hidden select take no focus. */
    var f = p.querySelector('.drawer input[type=search]:not([hidden]):not(.dd-s)') ||
      p.querySelector('.drawer input:not([type=hidden]):not([disabled]):not(.dd-s), .drawer .dd-b, .drawer select:not([aria-hidden]), .drawer .codebox .bt:not([hidden]), .side .nav');
    if (f) f.focus({ preventScroll: true });
  }
  /* While a panel or the menu is open, what lies behind it can't be reached,
     and closing it gives the cursor back to what opened it. The menu is a
     part of the page from 1024px up, and hides nothing there. */
  var narrow = window.matchMedia('(max-width: 1023px)'), off = [], opener = null;
  function behind() {
    off.forEach(function (el) { el.inert = false; });
    off = [];
    var p = openPanel() || document.querySelector('.panel.open');
    if (p && p.id === 'menu') p = narrow.matches ? p.querySelector('.side') : null;
    for (var el = p; el && el !== document.body; el = el.parentElement) {
      Array.prototype.forEach.call(el.parentElement.children, function (s) {
        if (s === el || s.inert || s.matches('.menu-scrim, .toast, script')) return;
        s.inert = true;
        off.push(s);
      });
    }
  }
  document.addEventListener('click', function (e) {
    var a = e.target.closest('a[href^="#"]');
    if (a && a.getAttribute('href').length > 1 && !a.closest('.panel, .side')) opener = a;
  });
  window.addEventListener('hashchange', function () {
    behind();
    if (openPanel()) { focusPanel(); return; }
    if (opener) opener.focus({ preventScroll: true });
    opener = null;
  });
  narrow.addEventListener('change', behind);
  /* After the rest of this script, which shows the picker's search box. */
  setTimeout(function () { behind(); focusPanel(); }, 0);
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape') return;
    var open = document.querySelector('.panel.open');
    /* With nothing behind it, leaving is going back. */
    if (open && open.hasAttribute('data-leave')) { location.href = open.querySelector('.scrim').href; return; }
    if (open) {
      open.classList.remove('open');
      behind();
      /* The page that opened an edit form was another load: the cursor goes
         back to the button for what was being edited. */
      var form = open.id.indexOf('edit-') === 0 && open.querySelector('form');
      var id = form && /\/(\d+)(\?|$)/.exec(form.getAttribute('action'));
      var from = id && document.querySelector('a[href$="edit=' + id[1] + '"]');
      if (from) from.focus();
      /* A reload of the address must not open it again. */
      var q = new URLSearchParams(location.search);
      if (q.has('edit') && history.replaceState) {
        q.delete('edit');
        history.replaceState(null, '', location.pathname + (String(q) ? '?' + q : '') + location.hash);
      }
      return;
    }
    if (openPanel()) history.back();
  });

  /* Time zone: a button that picks the zone this device is in. It only sets
     the select; the person still presses Save. Some browsers give an older
     name for a zone, which the option carries in data-also. */
  (function () {
    var zone = document.getElementById('zone'), bt = document.getElementById('zone-device'), here = '';
    if (!zone || !bt) return;
    try { here = Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch (e) {}
    if (here === 'Etc/UTC' || here === 'GMT') here = 'UTC';
    var at = Array.prototype.findIndex.call(zone.options, function (o) { return o.value === here || o.getAttribute('data-also') === here; });
    if (at < 0) return;
    function show() { bt.hidden = zone.selectedIndex === at; }
    bt.textContent = 'Use this device’s zone (' + zone.options[at].text + ')';
    bt.addEventListener('click', function () {
      zone.selectedIndex = at;
      zone.dispatchEvent(new Event('change', { bubbles: true }));
    });
    zone.addEventListener('change', show);
    show();
  })();

  /* The alerts table: the header box selects the page, and then offers
     every alert that matches. Without this each box and the form's buttons
     work as they are. */
  (function () {
    var bulk = document.getElementById('bulk-form');
    if (!bulk) return;
    var page = document.getElementById('bulk-page'), allBt = document.getElementById('bulk-all');
    var scope = document.getElementById('bulk-scope'), says = document.getElementById('bulk-count');
    var boxes = Array.prototype.slice.call(document.querySelectorAll('input[name=id][form=bulk-form]'));
    var total = parseInt(bulk.getAttribute('data-total'), 10);
    function show() {
      var n = boxes.filter(function (b) { return b.checked; }).length;
      page.checked = n === boxes.length;
      page.indeterminate = n > 0 && n < boxes.length;
      allBt.hidden = !(scope.disabled && n === boxes.length && total > n);
      says.textContent = !scope.disabled ? 'All ' + total + ' selected' : n ? n + ' selected' : '';
      /* Nothing ticked, nothing to act on: the bar waits for a tick. */
      bulk.classList.toggle('idle', scope.disabled && !n);
    }
    page.hidden = false;
    /* The bar opens over the list: the rows stay where they are, so that a
       second quick press meets the box it was meant for. */
    function still(box) {
      var at = box.getBoundingClientRect().top;
      scope.disabled = true;
      show();
      window.scrollBy({ top: box.getBoundingClientRect().top - at, behavior: 'instant' });
    }
    /* With data-whole the box takes everything there is, not only the rows
       shown: one tick is "all of them". */
    page.addEventListener('change', function () {
      boxes.forEach(function (b) { b.checked = page.checked; });
      still(page);
      if (page.checked && page.hasAttribute('data-whole') && total > boxes.length) {
        scope.disabled = false;
        show();
      }
    });
    boxes.forEach(function (b) { b.addEventListener('change', function () { still(b); }); });
    /* Enter on a box sends nothing: the ticks stay. */
    boxes.concat(page).forEach(function (b) {
      b.addEventListener('keydown', function (e) { if (e.key === 'Enter') e.preventDefault(); });
    });
    allBt.addEventListener('click', function () {
      scope.disabled = false;
      show();
      page.focus();
    });
    /* A page come back to keeps its ticks but not what was offered. */
    window.addEventListener('pageshow', show);
    show();
  })();

  /* Who an email from Admin goes to: tick everybody, those not emailed yet, or
     nobody. Without this each box works as it is. */
  (function () {
    var tools = document.querySelector('[data-ticks]');
    if (!tools) return;
    var says = tools.querySelector('[data-ticked]');
    var boxes = Array.prototype.slice.call(document.querySelectorAll('#people input[type=checkbox]'));
    function show() {
      says.textContent = boxes.filter(function (b) { return b.checked; }).length + ' of ' + boxes.length + ' picked';
    }
    tools.addEventListener('click', function (e) {
      var bt = e.target.closest('[data-tick]');
      if (!bt) return;
      var what = bt.getAttribute('data-tick');
      boxes.forEach(function (b) { b.checked = what === 'all' || what === 'fresh' && b.hasAttribute('data-fresh'); });
      show();
    });
    boxes.forEach(function (b) { b.addEventListener('change', show); });
    window.addEventListener('pageshow', show);
    tools.hidden = false;
    show();
  })();

  /* The alert picker: search, category, select all, and the Free plan's limit
     kept as you pick. The server checks the limit as well. */
  var form = document.getElementById('alert-form');
  if (!form) return;
  var search = document.getElementById('pick-search'), count = document.getElementById('pick-count');
  var cat = document.getElementById('pick-cat'), allPick = document.getElementById('pick-all');
  var clearPick = document.getElementById('pick-clear'), selected = document.getElementById('pick-selected');
  var submit = document.getElementById('pick-submit'), none = document.getElementById('pick-none');
  /* The services only: the channel boxes below look the same. */
  var options = Array.prototype.slice.call(form.querySelectorAll('.plist .popt'));
  var room = form.hasAttribute('data-room') ? parseInt(form.getAttribute('data-room'), 10) : -1;
  search.hidden = false;
  document.getElementById('pick-tools').hidden = false;

  function box(o) { return o.querySelector('input'); }
  /* What the search and the category show now. A hidden pick stays picked. */
  function shown() { return options.filter(function (o) { return o.style.display !== 'none'; }); }
  function picked() { return options.filter(function (o) { return box(o).checked; }).length; }

  function update() {
    var n = picked();
    if (room >= 0) {
      options.forEach(function (o) {
        var i = box(o), full = !i.checked && n >= room;
        i.disabled = full;
        o.toggleAttribute('aria-disabled', full);
      });
      count.textContent = n > room ? 'Untick ' + (n - room) + ' to fit the Free limit.' :
        n === room ? 'That is the Free limit. Pro covers every service we track.' : 'You can add ' + (room - n) + ' more on Free.';
    }
    var list = shown(), filtered = search.value.trim() !== '' || cat.value !== '';
    var want = list.filter(function (o) { return !box(o).checked; }).length;
    var tooMany = room >= 0 && want > room - n;
    /* More than the plan has room for: nothing to offer, the line under the
       list says how many can be added. */
    allPick.hidden = tooMany;
    allPick.textContent = 'Select all ' + list.length + (filtered ? ' shown' : '');
    allPick.setAttribute('aria-disabled', String(tooMany || want === 0));
    selected.textContent = n + ' selected';
    submit.textContent = n > 1 ? 'Add ' + n + ' alerts' : 'Add alert';
    none.hidden = list.length > 0 || options.length === 0;
  }
  function filter() {
    var q = search.value.trim().toLowerCase(), c = cat.value;
    options.forEach(function (o) {
      var on = o.getAttribute('data-name').indexOf(q) >= 0 && (c === '' || o.getAttribute('data-cat') === c);
      o.style.display = on ? '' : 'none';
    });
    update();
  }
  search.addEventListener('input', filter);
  /* Enter in the search box is not "add what is picked". */
  search.addEventListener('keydown', function (e) { if (e.key === 'Enter') e.preventDefault(); });
  cat.addEventListener('change', filter);
  function tick(list, on) {
    list.forEach(function (o) { box(o).checked = on; box(o).disabled = false; });
    form.dispatchEvent(new Event('change'));
  }
  allPick.addEventListener('click', function () {
    if (allPick.getAttribute('aria-disabled') !== 'true') tick(shown(), true);
  });
  clearPick.addEventListener('click', function () { tick(options, false); });
  /* The drift box shows once a picked service has drift checks. */
  var driftBox = document.getElementById('drift-box');
  if (driftBox) {
    var showDrift = function () {
      var on = !!form.querySelector('.popt[data-drift] input:checked');
      driftBox.hidden = !on;
      if (!on) driftBox.querySelector('input').checked = false;
    };
    form.addEventListener('change', showDrift);
    showDrift();
  }
  form.addEventListener('change', update);
  filter();
})();

/* The page a sign-in link opens finishes signing in at once: it sends its
   one form. Opening the link (a GET) uses nothing; this POST does. Without
   JavaScript the form's button does the same. */
(function () {
  var f = document.getElementById('magic-confirm');
  if (!f) return;
  var b = f.querySelector('button[type="submit"]');
  if (b) {
    b.disabled = true; b.textContent = 'Signing you in…';
    /* A send that never answers gives the button back. */
    setTimeout(function () { b.disabled = false; b.textContent = 'Sign in'; }, 8000);
  }
  f.submit();
})();

/* Setting up alerts: the services past the plan's number wait until another
   is taken off, and the long list can be searched. Without this file the
   server counts the picks and says so. */
(function () {
  var box = document.getElementById('picks');
  if (!box) return;
  var most = Number(box.getAttribute('data-most'));
  var count = document.getElementById('picks-count');
  var all = Array.prototype.slice.call(box.querySelectorAll('.pick input'));
  function tell() {
    var n = all.filter(function (i) { return i.checked; }).length;
    all.forEach(function (i) { i.disabled = !i.checked && n >= most; });
    count.textContent = n >= most ? n + ' of ' + most + ' picked. Take one off to swap it.' : n + ' of ' + most + ' picked' + (box.getAttribute('data-free') === 'no' ? '.' : ', free.');
  }
  box.addEventListener('change', function () {
    tell();
    /* "Pick at least one service first" is done with once one is picked. */
    var wrong = document.querySelector('#connect-error[data-pick-one]');
    if (wrong && box.querySelector('.pick input:checked')) wrong.hidden = true;
  });
  tell();
  var find = document.getElementById('pick-find');
  if (!find) return;
  find.hidden = false;
  find.addEventListener('input', function () {
    var q = find.value.trim().toLowerCase();
    document.querySelectorAll('#pick-rest .tab').forEach(function (l) {
      l.hidden = q !== '' && l.getAttribute('data-name').indexOf(q) < 0;
    });
  });
  find.addEventListener('keydown', function (e) { if (e.key === 'Enter') e.preventDefault(); });
})();
