/* Product analytics (PostHog). The layout loads this file only when
   POSTHOG_KEY is configured.

   Fixed text, the same for every visitor: what differs per page is read from
   the data attributes of the tag that loaded this file, so the
   Content-Security-Policy needs no inline script (internal/web/csp.go).
     data-posthog-key     the public project key
     data-posthog-host    where events are sent (connect-src)
     data-posthog-assets  where PostHog's library is loaded from (script-src)
     data-posthog-ui      the PostHog app, when host is our own proxy path
     data-posthog-id      the signed-in visitor, "user_<id>"; absent when signed out */
(function () {
  var me = document.currentScript;
  if (!me) return;
  var key = me.getAttribute('data-posthog-key');
  var host = me.getAttribute('data-posthog-host');
  var assets = me.getAttribute('data-posthog-assets');
  var id = me.getAttribute('data-posthog-id');
  var ui = me.getAttribute('data-posthog-ui');
  if (!key || !host || !assets) return;
  /* A browser driven by a program (our release walks, tests) is not a
     visitor: PostHog is not loaded for it. The server skips its events by
     User-Agent too (analytics.Automated). */
  if (navigator.webdriver) return;
  var s = document.createElement('script');
  s.async = true;
  s.src = assets + '/static/array.js';
  s.onload = function () {
    if (!window.posthog) return;
    /* A session recording never holds what a visitor types: every input is
       masked, whatever the project's own setting says. */
    /* No cookie and no recording until the visitor accepts (consent.js):
       before that the identifier lives in memory, for one page only. */
    var granted = !!(window.opensiConsent && window.opensiConsent.granted());
    var options = { api_host: host, person_profiles: 'identified_only', capture_pageview: true, session_recording: { maskAllInputs: true },
      persistence: granted ? 'localStorage+cookie' : 'memory', disable_session_recording: !granted };
    if (ui) options.ui_host = ui;
    posthog.init(key, options);
    if (id) posthog.identify(id);
    document.addEventListener('opensi:consent', function (e) {
      posthog.set_config({ persistence: e.detail.granted ? 'localStorage+cookie' : 'memory', disable_session_recording: !e.detail.granted });
      if (e.detail.granted) posthog.startSessionRecording(); else posthog.stopSessionRecording();
    });
    document.body.addEventListener('htmx:pushedIntoHistory', function () { posthog.capture('$pageview'); });
    document.addEventListener('click', function (e) {
      var b = e.target.closest('[data-copy]');
      if (b) posthog.capture(b.getAttribute('data-event') || 'snippet_copied', { path: location.pathname });
    });
  };
  document.head.appendChild(s);
})();
