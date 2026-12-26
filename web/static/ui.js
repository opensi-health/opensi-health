/* Controls. Everything here only helps: each form works without it.

   1. A select in the signed-in pages (select.in), or any select.sel, becomes
      a dropdown: a button that opens a list (role=listbox). The native
      select stays in the form, hidden, and is what the form sends; each
      pick is written to it and fires its change event. Keys: arrows,
      Home, End, Page Up and Down, Enter or Space to pick, Escape or Tab to
      close, and typing a letter jumps to the first option it starts. A list
      longer than 8 has a search box.
   2. A form that is sent marks its button busy (aria-busy, disabled) until
      the next page comes, so a second press sends nothing twice.
   3. In the signed-in pages a field the browser refuses (empty, not an
      address) says why under itself, not in a bubble that goes away. */
(function () {
  'use strict';
  var seq = 0;
  function uid(p) { seq += 1; return p + '-' + seq; }

  /* 1. The dropdown. */
  function enhance(sel) {
    if (sel.multiple || sel.size > 1 || sel.closest('.dd')) return;
    var id = sel.id || (sel.id = uid('sel'));
    var wrap = document.createElement('div');
    wrap.className = 'dd';
    if (sel.style.width) { wrap.style.width = sel.style.width; wrap.style.display = 'inline-block'; }
    sel.parentNode.insertBefore(wrap, sel);
    wrap.appendChild(sel);

    var btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'in dd-b';
    btn.id = id + '-dd';
    btn.setAttribute('aria-haspopup', 'listbox');
    btn.setAttribute('aria-expanded', 'false');
    var val = document.createElement('span');
    val.className = 'v';
    btn.appendChild(val);

    var pop = document.createElement('div');
    pop.className = 'dd-p';
    var list = document.createElement('ul');
    list.className = 'dd-l';
    list.id = id + '-list';
    list.setAttribute('role', 'listbox');
    list.tabIndex = -1;
    btn.setAttribute('aria-controls', list.id);

    /* The select's label names the button and the list. */
    var label = sel.labels && sel.labels[0];
    if (label) {
      if (!label.id) label.id = uid('lbl');
      label.htmlFor = btn.id;
      /* A click on the label focuses the button, as it would the select; it
         does not open the list. */
      label.addEventListener('click', function (e) { e.preventDefault(); btn.focus(); });
      btn.setAttribute('aria-labelledby', label.id + ' ' + btn.id);
      list.setAttribute('aria-labelledby', label.id);
    } else if (sel.getAttribute('aria-label')) {
      btn.setAttribute('aria-label', sel.getAttribute('aria-label'));
      list.setAttribute('aria-label', sel.getAttribute('aria-label'));
    }
    if (sel.getAttribute('aria-describedby')) btn.setAttribute('aria-describedby', sel.getAttribute('aria-describedby'));

    var search = null, none = null;
    if (sel.options.length > 8) {
      search = document.createElement('input');
      search.type = 'search';
      search.className = 'in dd-s';
      search.placeholder = 'Search';
      search.autocomplete = 'off';
      search.setAttribute('aria-label', 'Search the list');
      search.setAttribute('aria-controls', list.id);
      pop.appendChild(search);
      none = document.createElement('div');
      none.className = 'dd-none';
      none.textContent = 'Nothing matches.';
      none.hidden = true;
    }
    pop.appendChild(list);
    if (none) pop.appendChild(none);

    var items = [];
    for (var i = 0; i < sel.options.length; i++) {
      var o = sel.options[i];
      var li = document.createElement('li');
      li.id = id + '-o' + i;
      li.setAttribute('role', 'option');
      li.textContent = o.textContent;
      li.setAttribute('data-i', String(i));
      if (o.disabled) li.setAttribute('aria-disabled', 'true');
      list.appendChild(li);
      items.push(li);
    }
    wrap.insertBefore(btn, sel);
    wrap.appendChild(pop);
    sel.tabIndex = -1;
    sel.setAttribute('aria-hidden', 'true');

    var active = -1;
    function shown() { return items.filter(function (li) { return !li.hidden && li.getAttribute('aria-disabled') !== 'true'; }); }
    function sync() {
      var k = sel.selectedIndex;
      val.textContent = k >= 0 ? sel.options[k].textContent : '';
      items.forEach(function (li, j) { li.setAttribute('aria-selected', String(j === k)); });
      btn.disabled = sel.disabled;
    }
    function mark(li) {
      items.forEach(function (x) { x.classList.remove('on'); });
      if (!li) { active = -1; list.removeAttribute('aria-activedescendant'); if (search) search.removeAttribute('aria-activedescendant'); return; }
      active = items.indexOf(li);
      li.classList.add('on');
      list.setAttribute('aria-activedescendant', li.id);
      if (search) search.setAttribute('aria-activedescendant', li.id);
      var top = li.offsetTop, bottom = top + li.offsetHeight;
      if (top < list.scrollTop) list.scrollTop = top;
      else if (bottom > list.scrollTop + list.clientHeight) list.scrollTop = bottom - list.clientHeight;
    }
    function isOpen() { return wrap.classList.contains('open'); }
    function open() {
      if (isOpen() || sel.disabled) return;
      document.querySelectorAll('.dd.open').forEach(function (d) { if (d !== wrap && d.ddClose) d.ddClose(false); });
      wrap.classList.add('open');
      btn.setAttribute('aria-expanded', 'true');
      /* Opens upward when there is no room under the button. */
      wrap.classList.remove('up');
      var r = btn.getBoundingClientRect(), h = pop.offsetHeight;
      var top = 0, end = window.visualViewport ? window.visualViewport.height : window.innerHeight;
      /* In a side panel the list can use the part that scrolls, not the
         panel's heading and buttons. */
      var part = wrap.closest('.db');
      if (part) { var pr = part.getBoundingClientRect(); top = Math.max(top, pr.top); end = Math.min(end, pr.bottom); }
      var room = end - r.bottom;
      if (room < h + 12 && r.top - top > room) wrap.classList.add('up');
      /* Near the right edge the list hangs from the button's right side. */
      wrap.classList.remove('end');
      if (pop.getBoundingClientRect().right > document.documentElement.clientWidth - 8) wrap.classList.add('end');
      if (search) { search.value = ''; filter(); }
      mark(items[sel.selectedIndex] || shown()[0]);
      (search || list).focus({ preventScroll: true });
    }
    function close(back) {
      if (!isOpen()) return;
      wrap.classList.remove('open', 'up', 'end');
      btn.setAttribute('aria-expanded', 'false');
      mark(null);
      if (back !== false) btn.focus();
    }
    wrap.ddClose = close;
    function pick(li) {
      if (!li || li.getAttribute('aria-disabled') === 'true') return;
      var k = Number(li.getAttribute('data-i'));
      var changed = sel.selectedIndex !== k;
      sel.selectedIndex = k;
      sync();
      close();
      if (changed) {
        sel.dispatchEvent(new Event('input', { bubbles: true }));
        sel.dispatchEvent(new Event('change', { bubbles: true }));
      }
    }
    function filter() {
      var q = search.value.trim().toLowerCase(), n = 0;
      items.forEach(function (li) { li.hidden = q !== '' && li.textContent.toLowerCase().indexOf(q) < 0; if (!li.hidden) n++; });
      none.hidden = n > 0;
      mark(shown()[0]);
    }
    var typed = '', typedAt = 0;
    function typeahead(ch) {
      var now = Date.now();
      typed = (now - typedAt > 700 ? '' : typed) + ch.toLowerCase();
      typedAt = now;
      var list2 = shown(), from = list2.indexOf(items[active]);
      var order = list2.slice(from + 1).concat(list2.slice(0, from + 1));
      if (typed.length > 1) order = list2.slice(Math.max(from, 0)).concat(list2.slice(0, Math.max(from, 0)));
      for (var j = 0; j < order.length; j++) {
        if (order[j].textContent.trim().toLowerCase().indexOf(typed) === 0) return order[j];
      }
      return null;
    }
    function keys(e) {
      var s = shown(), at = s.indexOf(items[active]);
      switch (e.key) {
        case 'ArrowDown': e.preventDefault(); mark(s[Math.min(at + 1, s.length - 1)] || s[0]); break;
        case 'ArrowUp': e.preventDefault(); if (e.altKey) { pick(items[active]); break; } mark(s[Math.max(at - 1, 0)] || s[0]); break;
        case 'Home': if (e.target === search) return; e.preventDefault(); mark(s[0]); break;
        case 'End': if (e.target === search) return; e.preventDefault(); mark(s[s.length - 1]); break;
        case 'PageDown': e.preventDefault(); mark(s[Math.min(at + 8, s.length - 1)]); break;
        case 'PageUp': e.preventDefault(); mark(s[Math.max(at - 8, 0)]); break;
        case 'Enter': e.preventDefault(); pick(items[active]); break;
        case ' ': if (e.target === search) return; e.preventDefault(); pick(items[active]); break;
        case 'Escape': e.preventDefault(); e.stopPropagation(); close(); break;
        case 'Tab': close(false); break;
        default:
          if (e.target !== search && e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
            var hit = typeahead(e.key); if (hit) mark(hit);
          }
      }
    }

    btn.addEventListener('click', function () { if (isOpen()) close(); else open(); });
    btn.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); open(); return; }
      /* A letter on the closed button picks the next option it starts, as a
         native select does. */
      if (e.key.length === 1 && e.key !== ' ' && !e.ctrlKey && !e.metaKey && !e.altKey) {
        active = sel.selectedIndex;
        var hit = typeahead(e.key);
        if (hit) { e.preventDefault(); pick(hit); btn.focus(); }
      }
    });
    list.addEventListener('keydown', keys);
    if (search) {
      search.addEventListener('keydown', keys);
      search.addEventListener('input', filter);
    }
    list.addEventListener('mousemove', function (e) {
      var li = e.target.closest('li');
      if (li && li !== items[active] && li.getAttribute('aria-disabled') !== 'true') mark(li);
    });
    list.addEventListener('click', function (e) { pick(e.target.closest('li')); });
    document.addEventListener('pointerdown', function (e) { if (isOpen() && !wrap.contains(e.target)) close(false); });
    wrap.addEventListener('focusout', function (e) { if (isOpen() && e.relatedTarget && !wrap.contains(e.relatedTarget)) close(false); });
    /* A value set from elsewhere (a reset, a script) shows on the button. */
    sel.addEventListener('change', sync);
    if (sel.form) sel.form.addEventListener('reset', function () { setTimeout(sync, 0); });
    /* The browser focuses the hidden select when it refuses the form. */
    sel.addEventListener('focus', function () { btn.focus(); });
    sel.addEventListener('invalid', function () { btn.setAttribute('aria-invalid', 'true'); });
    sync();
  }

  /* 3. Field errors in words, under the field. */
  function fieldError(el) {
    var anchor = el.closest('.dd') || el;
    var fld = anchor.closest('.fld');
    var box = (fld || anchor.parentNode).querySelector(':scope > .ferr[data-for="' + el.name + '"]');
    if (!box) {
      box = document.createElement('span');
      box.className = 'ferr';
      box.id = uid('ferr');
      box.setAttribute('data-for', el.name);
      if (fld) fld.appendChild(box); else anchor.insertAdjacentElement('afterend', box);
    }
    box.textContent = el.validationMessage;
    var target = el.closest('.dd') ? el.closest('.dd').querySelector('.dd-b') : el;
    target.setAttribute('aria-invalid', 'true');
    var d = (target.getAttribute('aria-describedby') || '').split(' ').filter(Boolean);
    if (d.indexOf(box.id) < 0) { d.push(box.id); target.setAttribute('aria-describedby', d.join(' ')); }
    return target;
  }
  function clearError(el) {
    var target = el.closest('.dd') ? el.closest('.dd').querySelector('.dd-b') : el;
    if (target.getAttribute('aria-invalid') !== 'true' || !el.validity.valid) return;
    target.removeAttribute('aria-invalid');
    var scope = (el.closest('.dd') || el).closest('.fld') || el.parentNode;
    var box = scope && scope.querySelector('.ferr[data-for="' + el.name + '"]');
    if (box) box.remove();
  }

  function start() {
    document.querySelectorAll('.app select.in, .auth select.in, select.sel').forEach(enhance);

    /* A message the server sends back with a form (.err) belongs to that
       form: the form points to it, and a screen reader hears it. */
    document.querySelectorAll('.app .err, .auth .err').forEach(function (m) {
      var form = m.closest('form') || (m.nextElementSibling && m.nextElementSibling.matches && m.nextElementSibling.matches('form') ? m.nextElementSibling : null);
      if (!form) {
        var p = m.parentNode;
        form = p && p.querySelector(':scope > form, :scope > .pane form');
      }
      if (!form) return;
      if (!m.id) m.id = uid('err');
      var d = (form.getAttribute('aria-describedby') || '').split(' ').filter(Boolean);
      if (d.indexOf(m.id) < 0) { d.push(m.id); form.setAttribute('aria-describedby', d.join(' ')); }
      /* A field the message names (data-for) is marked and the message
         moves under it. */
      var f = m.getAttribute('data-for') && form.elements[m.getAttribute('data-for')];
      if (f && f.setAttribute) {
        f.setAttribute('aria-invalid', 'true');
        f.setAttribute('aria-describedby', ((f.getAttribute('aria-describedby') || '') + ' ' + m.id).trim());
      }
    });
  }

  /* 3, continued. Only in the signed-in pages and sign-in: the public forms
     keep the browser's own message. */
  document.addEventListener('invalid', function (e) {
    var el = e.target;
    if (!el.form || !el.closest('.app, .auth') || !el.name) return;
    e.preventDefault();
    var target = fieldError(el);
    var form = el.form;
    if (!form.ufFocus) {
      form.ufFocus = true;
      setTimeout(function () { form.ufFocus = false; }, 0);
      target.focus();
    }
  }, true);
  ['input', 'change'].forEach(function (t) {
    document.addEventListener(t, function (e) { if (e.target.form && e.target.name) clearError(e.target); }, true);
  });

  /* 2. A form that is sent marks its button busy. */
  function busy(btn, on) {
    if (!btn) return;
    if (on) {
      btn.setAttribute('aria-busy', 'true');
      /* After this turn, so the button's own name and value are still sent. */
      setTimeout(function () { btn.disabled = true; }, 0);
      /* A send that never answers (a download, a dropped line) gives the
         button back. */
      clearTimeout(btn.ufTimer);
      btn.ufTimer = setTimeout(function () { busy(btn, false); }, 10000);
    } else {
      btn.removeAttribute('aria-busy');
      btn.disabled = false;
      clearTimeout(btn.ufTimer);
    }
  }
  function submitter(form, e) {
    var b = e && e.submitter;
    if (b && b.matches('button, input[type=submit]')) return b;
    return form.querySelector('button[type=submit], button:not([type]), input[type=submit]');
  }
  document.addEventListener('submit', function (e) {
    var form = e.target;
    if (e.defaultPrevented || form.target === '_blank' || form.hasAttribute('hx-post') || form.hasAttribute('data-no-busy')) return;
    busy(submitter(form, e), true);
  });
  /* htmx sends its forms itself. */
  var last = null;
  document.addEventListener('submit', function (e) { last = e.submitter || null; }, true);
  document.addEventListener('htmx:beforeRequest', function (e) {
    var form = e.detail && e.detail.elt;
    if (!form || form.tagName !== 'FORM') return;
    var b = last && form.contains(last) ? last : submitter(form);
    form.ufBusy = b;
    busy(b, true);
  });
  document.addEventListener('htmx:afterRequest', function (e) {
    var form = e.detail && e.detail.elt;
    if (form && form.ufBusy) { busy(form.ufBusy, false); form.ufBusy = null; }
  });
  /* Back to a page from the browser's cache: its buttons work again. */
  window.addEventListener('pageshow', function (e) {
    if (!e.persisted) return;
    document.querySelectorAll('[aria-busy="true"]').forEach(function (b) { busy(b, false); });
  });

  /* An email shown before it goes: the frame is as tall as the email. */
  function fit(f, again) {
    var d = f.contentDocument;
    /* A phone's address bar changes the height of the window all the time. */
    if (!d || !d.body || again && f.fitAt === f.clientWidth) return;
    f.fitAt = f.clientWidth;
    f.style.height = '0';
    f.style.height = Math.ceil(d.documentElement.scrollHeight) + 'px';
  }
  function fits() { document.querySelectorAll('iframe[data-fit]').forEach(function (f) { fit(f, true); }); }
  function frames() {
    document.querySelectorAll('iframe[data-fit]').forEach(function (f) { f.addEventListener('load', function () { fit(f); }); });
    document.querySelectorAll('iframe[data-fit]').forEach(function (f) { fit(f); });
    window.addEventListener('resize', fits);
  }

  /* Buttons that fill in a day: "3 months". The one that fits is marked. */
  function spans() {
    document.querySelectorAll('[data-spans]').forEach(function (row) {
      var day = document.getElementById(row.getAttribute('data-spans'));
      var bts = Array.prototype.slice.call(row.querySelectorAll('[data-day]'));
      if (!day) return;
      function mark() { bts.forEach(function (b) { b.setAttribute('aria-pressed', String(b.getAttribute('data-day') === day.value)); }); }
      row.addEventListener('click', function (e) {
        var b = e.target.closest('[data-day]');
        if (b) { day.value = b.getAttribute('data-day'); mark(); }
      });
      day.addEventListener('input', mark);
      window.addEventListener('pageshow', mark);
      row.hidden = false;
      mark();
    });
  }

  /* A page that waits for its first result opens again by itself, unless
     something is being typed or ticked on it, and not without end. */
  function refresh() {
    var el = document.querySelector('[data-refresh]'), key = 'opensi-refresh:' + location.pathname, n = 0, touched = false;
    if (!el) return;
    try { n = Number(sessionStorage.getItem(key)) || 0; } catch (e) { return; }
    if (n >= 15) return;
    ['input', 'pointerdown', 'keydown'].forEach(function (t) { document.addEventListener(t, function () { touched = true; }); });
    setTimeout(function () {
      if (touched || location.hash) return;
      try { sessionStorage.setItem(key, n + 1); } catch (e) { return; }
      location.replace(location.pathname);
    }, el.getAttribute('data-refresh') * 1000);
  }
  window.addEventListener('load', refresh);

  function begin() { start(); frames(); spans(); }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', begin);
  else begin();
})();
