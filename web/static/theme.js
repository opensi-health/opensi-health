/* Loaded in the head, before anything draws, so a theme the visitor picked
   never flashes. With none picked, the device's theme stands. */
(function () {
  try {
    var t = localStorage.getItem('theme');
    if (t === 'light' || t === 'dark') document.documentElement.setAttribute('data-theme', t);
  } catch (e) {}
})();
