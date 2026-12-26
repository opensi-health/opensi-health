/* The pages about the sponsor's sign. A logo that was picked shows on the sign
 * in the picture. One that is an SVG, too large or too heavy is drawn anew here,
 * as a PNG that the form takes; the file itself then stays in the browser. */
(function () {
  'use strict';
  var form = document.getElementById('sponsor-form'), here = document.querySelector('[data-sign-here]');
  if (!form) return;
  var said = document.getElementById('ask-error');
  if (said) said.focus();

  /* A check takes a while: one press is enough, and the button says so. */
  form.addEventListener('submit', function (e) {
    var b = form.querySelector('[data-wait]'), note = form.querySelector('[data-waiting]');
    if (form.dataset.sent) { e.preventDefault(); return; }
    form.dataset.sent = '1';
    b.dataset.was = b.textContent; b.textContent = b.getAttribute('data-wait'); b.setAttribute('aria-disabled', 'true'); note.hidden = false;
  });
  window.addEventListener('pageshow', function () {
    var b = form.querySelector('[data-wait]');
    if (!form.dataset.sent) return;
    delete form.dataset.sent; b.textContent = b.dataset.was; b.removeAttribute('aria-disabled'); form.querySelector('[data-waiting]').hidden = true;
  });

  var file = form.querySelector('[type=file]');
  if (!file || !here) return;
  var wrong = form.querySelector('[data-logo-error]'), help = document.getElementById('sp-logo-help'), img = here.querySelector('img'), word = here.querySelector('b'),
    first = img.getAttribute('src'), max = +form.getAttribute('data-max'), url = '', turn = 0, SIDE = 1024, LEAST = 128, MOST = 2048;
  var draws = typeof DataTransfer === 'function' && typeof HTMLCanvasElement.prototype.toBlob === 'function';
  if (draws) { help.textContent = help.getAttribute('data-any'); file.accept += ',image/svg+xml'; }

  function show(src) { img.hidden = !src; word.hidden = !!src; if (src) img.src = src; else img.removeAttribute('src'); }
  function fail(text) { wrong.textContent = text; wrong.hidden = false; file.setCustomValidity(text); show(first); }
  function read(f) {
    return new Promise(function (ok, no) {
      var p = new Image();
      if (url) URL.revokeObjectURL(url);
      url = URL.createObjectURL(f);
      p.onload = function () { ok(p); }; p.onerror = no; p.src = url;
    });
  }
  /* A PNG of the picture, its longer side SIDE at most. An SVG has no size of
     its own that matters, so it is drawn that large. */
  function draw(p, vector) {
    var w = p.naturalWidth || SIDE, h = p.naturalHeight || SIDE, k = vector ? SIDE / Math.max(w, h) : Math.min(1, SIDE / Math.max(w, h)), c = document.createElement('canvas');
    c.width = Math.max(1, Math.round(w * k)); c.height = Math.max(1, Math.round(h * k));
    c.getContext('2d').drawImage(p, 0, 0, c.width, c.height);
    return new Promise(function (ok, no) { c.toBlob(function (b) { if (b) ok(b); else no(); }, 'image/png'); });
  }
  file.addEventListener('change', function () {
    var f = file.files[0], mine = ++turn;
    wrong.hidden = true; file.setCustomValidity('');
    if (!f) { show(first); return; }
    var vector = f.type === 'image/svg+xml';
    if (!/^image\/(png|jpeg|webp)$/.test(f.type) && !(vector && draws)) { fail('That is no PNG, JPEG' + (draws ? ', WebP or SVG' : ' or WebP') + ' file. Pick another one.'); return; }
    file.setCustomValidity('One moment: your logo is being read.');
    read(f).then(function (p) {
      if (mine !== turn) return null;
      var side = Math.max(p.naturalWidth, p.naturalHeight);
      if (!vector && side < LEAST) { fail('That picture is ' + p.naturalWidth + ' by ' + p.naturalHeight + ' pixels. Its longer side needs ' + LEAST + ' or more.'); return null; }
      if (!vector && side <= MOST && f.size <= max) return f;
      if (!draws) { fail('That file is too large. Send one of up to 2 MB and 2048 pixels.'); return null; }
      return draw(p, vector).then(function (b) {
        if (mine !== turn) return null;
        var t = new DataTransfer(), n = new File([b], 'logo.png', { type: 'image/png' });
        t.items.add(n); file.files = t.files;
        return n;
      });
    }).then(function (n) {
      if (!n || mine !== turn) return;
      if (n.size > max) { fail('That file is too large. Send one of up to 2 MB.'); return; }
      file.setCustomValidity(''); URL.revokeObjectURL(url); url = URL.createObjectURL(n); show(url);
    }).catch(function () { if (mine === turn) fail('That file could not be read as a picture. Pick another one.'); });
  });
})();
