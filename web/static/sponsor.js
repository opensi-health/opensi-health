/* The page about the sponsor's sign: the logo that was picked shows on the
 * sign in the picture. The file stays in the browser until the form is sent. */
(function () {
  'use strict';
  var form = document.getElementById('sponsor-form'), here = document.querySelector('[data-sign-here]');
  if (!form || !here) return;
  var file = form.querySelector('[type=file]'), wrong = form.querySelector('[data-logo-error]'), img = here.querySelector('img'), word = here.querySelector('b'), url = '';
  function show(on) { img.hidden = !on; word.hidden = on; }
  file.addEventListener('change', function () {
    var f = file.files[0], bad = !!f && (f.size > +form.getAttribute('data-max') || !/^image\/(png|jpeg|webp)$/.test(f.type));
    wrong.hidden = !bad;
    file.setCustomValidity(bad ? wrong.textContent : '');
    if (url) URL.revokeObjectURL(url);
    url = f && !bad ? URL.createObjectURL(f) : '';
    if (url) img.src = url;
    show(!!url);
  });
  var said = document.getElementById('ask-error');
  if (said) said.focus();
})();
