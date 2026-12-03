// rysh web push service worker (row W5, W-G1). Served at the daemon root (/sw.js, scope /).
// A push carries the rysh server's fixed text and ids only ({title, body, data: {kind, pane}}); a click opens
// the web UI on that pane (/?pane=<id>), reusing an open rysh tab when there is one.
self.addEventListener('push', (event) => {
  let d = {};
  try {
    d = event.data ? event.data.json() : {};
  } catch (e) {
    d = {};
  }
  const data = d && typeof d.data === 'object' && d.data ? d.data : {};
  const opts = { body: String(d.body || ''), data };
  if (typeof data.pane === 'string' && data.pane) {
    opts.tag = 'pane-' + data.pane;
    opts.renotify = true;
  }
  const show = self.registration.showNotification(String(d.title || 'rysh'), opts);
  event.waitUntil(show);
});

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const pane = event.notification.data && event.notification.data.pane;
  const ok = typeof pane === 'string' && /^[A-Za-z0-9_-]{1,64}$/.test(pane);
  const url = ok ? '/?pane=' + encodeURIComponent(pane) : '/';
  event.waitUntil(
    clients.matchAll({ type: 'window', includeUncontrolled: true }).then((list) => {
      // An open rysh tab: tell it which pane (it focuses the pane and opens the reply box) and focus it. No
      // navigate: that rejects for a tab this worker does not control, and would reload the UI (desktop review).
      for (const c of list) {
        if ('focus' in c && 'postMessage' in c) {
          if (ok) c.postMessage({ type: 'rysh-push-open', pane });
          return c.focus();
        }
      }
      return clients.openWindow(url);
    }),
  );
});
