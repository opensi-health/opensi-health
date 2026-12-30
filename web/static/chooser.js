/* Use the AI you already have. A press on an app with a link of its own opens
 * it with us filled in and copies the sentence to say; one quiet line on the
 * page says what is left. An app without such a link shows the one line to
 * paste. "Another AI app" lists them all. Without a script the links still open
 * the apps, or lead to their pages under /ai.
 *
 * Where the page shows all the apps itself (data-stay), they stay where they
 * are, the line comes under them, and the window only holds a line to paste.
 *
 * The apps are the links the server wrote (chooserApps in home.go). A press
 * says so with "opensi:asked", and static/watch.js looks for what came of it.
 */
(function () {
  'use strict';

  var box = document.getElementById('chooser'), row = document.querySelector('[data-ai]'), after = document.querySelector('.ai-after');
  if (!box || !box.showModal || !row || !after) return;
  var one = function (q) { return box.querySelector(q); };

  /* The sentence, with the address in the box if it is one. */
  function ask() {
    var i = document.getElementById('watch-url'), a = i ? i.value.trim().replace(/^https?:\/\//i, '').replace(/[\/?#].*$/, '').toLowerCase() : '';
    return box.getAttribute('data-ask').replace('my app', /^[a-z0-9-]+(\.[a-z0-9-]+)+(:\d+)?$/.test(a) ? a : 'my app');
  }
  function copy(text) {
    return navigator.clipboard ? navigator.clipboard.writeText(text) : Promise.reject();
  }
  function show(step) {
    if (!box.open) box.showModal();
    Array.prototype.forEach.call(box.querySelectorAll('[data-step]'), function (s) { s.hidden = s.getAttribute('data-step') !== step; });
    one('[data-step="' + step + '"] h2').focus();
  }
  var stay = row.hasAttribute('data-stay'), touch = matchMedia('(max-width: 759px) and (pointer: coarse)');
  function line(on) { row.hidden = on && !stay; after.hidden = !on; }

  function press(a, e) {
    var d = a.dataset, said = ask();
    document.dispatchEvent(new Event('opensi:asked'));
    if (d.line) {
      e.preventDefault();
      var text = d.line.replace('{ask}', '"' + said + '"'), go = one('[data-copy-go]'), opens = a.target === '_blank';
      one('[data-title]').textContent = 'Add us to ' + d.app;
      one('[data-do-text]').textContent = d.do;
      one('[data-code]').textContent = text;
      go.textContent = opens ? 'Copy and open ' + d.app : 'Copy';
      go.setAttribute('data-text', text);
      if (opens) { go.href = a.href; go.target = '_blank'; go.rel = 'noopener'; go.removeAttribute('tabindex'); } else { go.removeAttribute('href'); go.tabIndex = 0; }
      show('do');
      return;
    }
    /* The link itself opens the app: nothing here may get in its way. */
    if (box.open) box.close();
    var words = after.querySelector('[data-after-text]'), again = after.querySelector('[data-go]');
    words.textContent = d.after;
    again.href = a.href; again.target = a.target; again.hidden = false;
    copy(said).catch(function () { words.textContent = d.after.replace('paste', 'say “' + said.replace(/[.?]$/, '') + '”'); });
    line(true);
  }

  document.addEventListener('click', function (e) {
    var t = e.target.closest ? e.target.closest('[data-chooser], [data-app], [data-other], [data-copy-go]') : null;
    if (!t || e.ctrlKey || e.metaKey || e.shiftKey) return;
    if (t.hasAttribute('data-chooser')) { e.preventDefault(); show('pick'); }
    else if (t.hasAttribute('data-other')) { line(false); show('pick'); }
    else if (t.hasAttribute('data-copy-go')) copy(t.getAttribute('data-text')).then(function () { t.textContent = 'Copied'; }, function () { getSelection().selectAllChildren(one('[data-code]')); });
    else if (t.dataset.desk && touch.matches) { e.preventDefault(); location.href = t.dataset.desk; }
    else press(stay ? t : one('[data-app="' + t.dataset.app + '"]'), e);
  });
  box.addEventListener('keydown', function (e) { if (e.key === 'Enter' && e.target.matches('[data-copy-go]:not([href])')) e.target.click(); });
  box.addEventListener('click', function (e) { if (e.target === box || e.target.closest('[data-close]')) box.close(); });
})();
