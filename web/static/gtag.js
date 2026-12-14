/* Google Analytics (gtag.js). The layout loads this file only when
   GOOGLE_TAG_ID is configured.

   Fixed text, the same for every visitor: the tag ID is read from the
   data-id attribute of the tag that loaded this file, so the
   Content-Security-Policy needs no inline script (internal/web/csp.go).

   Consent comes first: storage is denied before the tag is configured, so
   Google's library sets no cookie until the visitor accepts (consent.js).
   Advertising storage is never granted; this site shows no Google ads. */
(function () {
  var me = document.currentScript;
  if (!me) return;
  var id = me.getAttribute('data-id');
  if (!id) return;
  var granted = !!(window.opensiConsent && window.opensiConsent.granted());
  window.dataLayer = window.dataLayer || [];
  window.gtag = function () { window.dataLayer.push(arguments); };
  window.gtag('consent', 'default', {
    ad_storage: 'denied', ad_user_data: 'denied', ad_personalization: 'denied',
    analytics_storage: granted ? 'granted' : 'denied'
  });
  window.gtag('js', new Date());
  window.gtag('config', id);
  document.addEventListener('opensi:consent', function (e) {
    window.gtag('consent', 'update', { analytics_storage: e.detail.granted ? 'granted' : 'denied' });
  });
})();
