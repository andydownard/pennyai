// Groflo Service Worker — app shell caching for offline support and fast loads
// CACHE_NAME bumped from 'thriftly-v6' to 'groflo-v7' to invalidate old cache after rebrand,
// then to 'groflo-v8': v7 holds cross-origin Clerk responses and failed navigations,
// and the activate handler deletes every cache that is not the current one.
const CACHE_NAME = 'groflo-v8'

// App shell: cache on install
// NOTE: '/' is intentionally NOT cached in APP_SHELL because index.html
// contains Vite-hashed asset references that change on every deploy.
// Pre-caching it risks serving stale HTML referencing non-existent JS bundles.
const APP_SHELL = [
  '/manifest.json',
  '/penny.png?v=2',
  '/apple-touch-icon.png',
  '/favicon-32x32.png',
]

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(CACHE_NAME).then((cache) => cache.addAll(APP_SHELL))
  )
  self.skipWaiting()
})

self.addEventListener('activate', (event) => {
  // Clean up old caches
  event.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k)))
    )
  )
  self.clients.claim()
})

// Household nudges (web push, opt-in in Penny's settings). The server sends
// exactly two kinds, each as {"title": "..."}. A push must always show a
// notification, so anything unreadable shows a plain "Groflo" one.
self.addEventListener('push', (event) => {
  let title = ''
  try {
    title = event.data ? event.data.json().title : ''
  } catch {
    title = ''
  }
  event.waitUntil(
    self.registration.showNotification(typeof title === 'string' && title ? title : 'Groflo', { icon: '/penny.png?v=2' })
  )
})

// A tap on a nudge opens the shopping app: its open window if there is one
// (not the brand portal or an embed on the same origin), else a new one.
self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const open = () => self.clients.openWindow('/')
  event.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((windows) => {
      const app = windows.find((w) => {
        const url = new URL(w.url)
        return url.origin === self.location.origin && !/^\/(brand|embed)(\/|$)/.test(url.pathname)
      })
      return app ? app.focus().catch(open) : open()
    })
  )
})

self.addEventListener('fetch', (event) => {
  const url = new URL(event.request.url)

  // Same-origin GETs only. Anything else (a POST, or Clerk's Frontend API and Clerk JS
  // on another origin) goes straight to the network: it is never cached or served stale.
  if (event.request.method !== 'GET' || url.origin !== self.location.origin) {
    return
  }

  // Never cache API calls — always go to network
  if (url.pathname.startsWith('/api/') || url.pathname.startsWith('/auth/') || url.pathname.startsWith('/brand/')) {
    return
  }

  // For hashed static assets (Vite build output), cache-first (immutable)
  if (url.pathname.startsWith('/assets/') && url.pathname.match(/\.[a-f0-9]{8}\./)) {
    event.respondWith(
      caches.match(event.request).then((cached) => {
        if (cached) return cached
        return fetch(event.request).then((response) => {
          if (response.ok) {
            const clone = response.clone()
            caches.open(CACHE_NAME).then((cache) => cache.put(event.request, clone))
          }
          return response
        })
      })
    )
    return
  }

  // For navigation requests (HTML pages), network-first with offline fallback
  if (event.request.mode === 'navigate') {
    event.respondWith(
      fetch(event.request)
        .then((response) => {
          // A failed page (a deploy-time 502, say) must not become the offline shell.
          if (response.ok) {
            const clone = response.clone()
            caches.open(CACHE_NAME).then((cache) => cache.put(event.request, clone))
          }
          return response
        })
        .catch(() => caches.match('/'))
    )
    return
  }

  // For other static files (images, fonts), stale-while-revalidate
  event.respondWith(
    caches.match(event.request).then((cached) => {
      const fetched = fetch(event.request).then((response) => {
        if (response.ok && response.type === 'basic') {
          const clone = response.clone()
          caches.open(CACHE_NAME).then((cache) => cache.put(event.request, clone))
        }
        return response
      }).catch(() => cached)

      return cached || fetched
    })
  )
})
