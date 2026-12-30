// Hive hub GA4 loader. This is the hub twin of the spoke dashboard's NPS
// analytics gate (src/pkg/dashboard/static-src/js/nps.js): a browser sending
// Global Privacy Control or Do Not Track is treated as opted out, and so is
// a browser whose storage cannot be read (fail closed). The measurement ID
// is substituted by the hub from HIVE_HUB_GA4_MEASUREMENT_ID (analytics.go);
// when it is unset or malformed no gtag script is loaded and no event is
// sent, so opted-out and unconfigured hubs send nothing at all.
(function () {
  'use strict';
  var MEASUREMENT_ID = "__HIVE_HUB_GA4_MEASUREMENT_ID__";
  function analyticsOptedOut() {
    try {
      if (typeof navigator !== 'undefined' && (navigator.globalPrivacyControl === true || navigator.doNotTrack === '1')) return true;
      return localStorage.getItem('hive-analytics-opt-out-v1') === '1';
    } catch (e) { return true; }
  }
  var active = MEASUREMENT_ID !== '' && !analyticsOptedOut();
  window.dataLayer = window.dataLayer || [];
  // gtag stays defined in every mode so page code can call it
  // unconditionally; when GA4 is off or the viewer opted out it queues
  // nothing and sends nothing.
  window.gtag = active
    ? function () { window.dataLayer.push(arguments); }
    : function () {};
  // hiveHubAnalyticsEvent sends one custom hub event, or does nothing when
  // GA4 is disabled or the viewer opted out.
  window.hiveHubAnalyticsEvent = function (name, params) {
    if (active) window.gtag('event', name, params || {});
  };
  if (!active) return;
  window.gtag('js', new Date());
  // Automatic page views, Google signals and ad personalization are all
  // off, matching the NPS path; the explicit page_view below is the only
  // automatic hit, and custom events are the rest.
  window.gtag('config', MEASUREMENT_ID, { send_page_view: false, allow_google_signals: false, allow_ad_personalization_signals: false });
  window.gtag('event', 'page_view');
  var el = document.createElement('script');
  el.async = true;
  el.src = 'https://www.googletagmanager.com/gtag/js?id=' + encodeURIComponent(MEASUREMENT_ID);
  document.head.appendChild(el);
})();
