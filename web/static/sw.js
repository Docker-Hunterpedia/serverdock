// ServerDock's service worker (plan 0047, 47-E). It shows a push message, opens the panel on a click, and answers a
// page load that failed with a page that says so. It caches that page, its style and one icon, and nothing else:
// never an answer of the API and never a page of the panel. No polling and no background sync.
'use strict';

const CACHE = 'serverdock-offline-1';
const OFFLINE = '/offline.html';
const FILES = [OFFLINE, '/offline.css', '/icon-192.png'];

self.addEventListener('install', (event) => {
	// Fresh from the server, not from the browser's own cache.
	event.waitUntil(caches.open(CACHE).then((cache) => cache.addAll(FILES.map((f) => new Request(f, { cache: 'reload' })))));
	self.skipWaiting();
});

self.addEventListener('activate', (event) => {
	event.waitUntil(caches.keys().then((names) => Promise.all(names.filter((n) => n !== CACHE).map((n) => caches.delete(n)))));
});

self.addEventListener('fetch', (event) => {
	const request = event.request;
	const url = new URL(request.url);
	if (url.origin !== self.location.origin || request.method !== 'GET') return;
	// A page load, or one of the offline page's own two files. Everything else goes its way untouched.
	const own = FILES.includes(url.pathname) ? url.pathname : request.mode === 'navigate' ? OFFLINE : '';
	if (!own) return;
	event.respondWith(fetch(request).catch(async () => (await caches.match(own)) || Response.error()));
});

// Every push shows a notification, also one that cannot be read: a browser may take the permission away otherwise.
self.addEventListener('push', (event) => {
	let message = {};
	try {
		message = event.data.json() || {};
	} catch {
		/* the fixed sentence below */
	}
	const text = typeof message.body === 'string' && message.body ? message.body.slice(0, 200) : 'Something needs a look. Open ServerDock.';
	const options = { body: text, icon: '/icon-192.png' };
	// A newer message of the same thread replaces the older one, and is announced again.
	if (typeof message.tag === 'string' && message.tag) Object.assign(options, { tag: message.tag.slice(0, 64), renotify: true });
	event.waitUntil(self.registration.showNotification('ServerDock', options));
});

// A click opens the alerts. A window that is elsewhere is left where it is: it may hold a half-filled form.
self.addEventListener('notificationclick', (event) => {
	event.notification.close();
	event.waitUntil(
		self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((windows) => {
			const there = windows.find((w) => new URL(w.url).pathname === '/alerts');
			return there ? there.focus() : self.clients.openWindow('/alerts');
		})
	);
});
