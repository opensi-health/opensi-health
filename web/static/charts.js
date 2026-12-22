/* Chart hover for OpenSI Health. Progressive enhancement: every chart is a
   complete static SVG without this file. A chart opts in by carrying its
   points in data-chart (see internal/web/hover.go). Events are delegated to
   the document, so charts swapped in by HTMX work without re-binding. */
(function () {
  'use strict';
  var current = null, timer = 0;

  function points(host) {
    if (host.__points === undefined) {
      try { host.__points = JSON.parse(host.getAttribute('data-chart')); } catch (e) { host.__points = null; }
    }
    return host.__points;
  }

  function el(cls) { var d = document.createElement('div'); d.className = cls; return d; }

  function overlay(host, d) {
    if (host.__overlay && host.__overlay.line.isConnected) return host.__overlay;
    var o = { line: el('chart-line'), tip: el('chart-tip'), dots: [], rows: [] };
    o.head = el('chart-tip-head');
    o.tip.appendChild(o.head);
    for (var s = 0; s < d.name.length; s++) {
      var dot = el('chart-dot');
      dot.style.background = d.colour[s];
      o.dots.push(dot);
      host.appendChild(dot);

      var row = el('chart-tip-row'), key = el('chart-tip-key'), name = document.createElement('span'), val = el('chart-tip-val');
      key.style.background = d.colour[s];
      name.textContent = d.name[s];
      row.appendChild(key); row.appendChild(name); row.appendChild(val);
      o.rows.push(val);
      o.tip.appendChild(row);
    }
    host.appendChild(o.line);
    host.appendChild(o.tip);
    host.__overlay = o;
    return o;
  }

  function show(host, clientX) {
    var d = points(host);
    if (!d || !d.x || !d.x.length) return;
    var box = host.getBoundingClientRect();
    if (!box.width) return;

    var f = (clientX - box.left) / box.width, best = 0, gap = Infinity;
    for (var i = 0; i < d.x.length; i++) {
      var g = Math.abs(d.x[i] - f);
      if (g < gap) { gap = g; best = i; }
    }

    var o = overlay(host, d), x = d.x[best] * box.width;
    o.line.style.left = x + 'px';
    o.head.textContent = d.label[best];
    for (var s = 0; s < o.dots.length; s++) {
      o.dots[s].style.left = x + 'px';
      // A point below 0 has no data: it draws no dot.
      o.dots[s].style.display = d.y[s][best] < 0 ? 'none' : '';
      o.dots[s].style.top = (d.y[s][best] * box.height) + 'px';
      o.rows[s].textContent = d.value[s][best];
    }

    host.classList.add('chart-on');

    // Keep the tooltip inside the chart. On a tall chart it sits beside the
    // crosshair so it never covers the point it describes; on a short one
    // (a sparkline) it sits above.
    var w = o.tip.offsetWidth, tall = box.height >= 90;
    var left = tall ? (x + 12 + w > box.width ? x - 12 - w : x + 12) : x - w / 2;
    o.tip.style.left = Math.max(0, Math.min(box.width - w, left)) + 'px';
    if (!tall) { o.tip.style.top = 'auto'; o.tip.style.bottom = (box.height + 6) + 'px'; }
    else { o.tip.style.bottom = 'auto'; o.tip.style.top = '6px'; }
  }

  function hide(host) { if (host) host.classList.remove('chart-on'); }

  function track(e) {
    clearTimeout(timer);
    var host = e.target.closest ? e.target.closest('[data-chart]') : null;
    if (current && current !== host) hide(current);
    current = host;
    if (host) show(host, e.clientX);
  }

  document.addEventListener('pointermove', track, { passive: true });
  document.addEventListener('pointerdown', track, { passive: true });
  // A mouse that leaves the page hides the value at once. A finger has no
  // hover: the value stays 1.8 s after it lifts, so it can be read uncovered.
  // The browser reports a lifted finger as leaving too, which must not count.
  function leave(e) {
    var left = e.type === 'pointerleave';
    if (e.pointerType !== 'touch') { if (left) { hide(current); current = null; } return; }
    if (left) return;
    clearTimeout(timer);
    timer = setTimeout(function () { hide(current); current = null; }, 1800);
  }

  document.addEventListener('pointerleave', leave);
  document.addEventListener('pointerup', leave);
  document.addEventListener('pointercancel', leave);
})();
