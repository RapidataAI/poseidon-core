// The dashboard's PWA worker: install needs a fetch handler, which caches only Vite's hashed /assets/
// (a cached page or API answer serves stale state or breaks login). Modules' serviceWorkerScripts run in it.
const CACHE = 'poseidon-assets-v2';

// Only the build's own /assets/ scripts: other same-origin paths (the dump) serve user files.
const IMPORTABLE = /^\/assets\/[\w.-]+\.js$/;
for (const src of new URL(self.location.href).searchParams.getAll('import')) {
  if (IMPORTABLE.test(src)) importScripts(src);
}

self.addEventListener('install', () => self.skipWaiting());

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim()),
  );
});

self.addEventListener('fetch', (event) => {
  const { request } = event;
  if (request.method !== 'GET') return;

  const url = new URL(request.url);
  // Only the immutable, content-hashed build assets are safe to cache. Anything
  // else (navigations, API, auth, live streams) goes straight to the network.
  if (url.origin !== self.location.origin || !url.pathname.startsWith('/assets/')) return;

  event.respondWith(
    caches.open(CACHE).then(async (cache) => {
      const hit = await cache.match(request);
      if (hit) return hit;
      const response = await fetch(request);
      if (response.ok) cache.put(request, response.clone());
      return response;
    }),
  );
});
