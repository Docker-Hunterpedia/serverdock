// Preview only: what fills the disk and what can be freed. Volumes and databases are never in the list of what is freed.
export type FreeItem = { id: string; label: string; mb: number; detail: string; effect: string };

export const free = $state<{ items: FreeItem[] }>({
	items: [
		{ id: 'images', label: 'Unused images', mb: 3180, detail: 'Old versions of your apps that no container uses.', effect: 'Going back to a very old version of an app needs a new build.' },
		{ id: 'cache', label: 'Build cache', mb: 2458, detail: 'Saved steps of earlier builds.', effect: 'The next build of each app is slower.' },
		{ id: 'containers', label: 'Stopped containers', mb: 120, detail: 'Containers that ran once and ended.', effect: 'Their last output is removed with them.' },
		{ id: 'logs', label: 'Old system logs', mb: 640, detail: 'System logs older than 14 days.', effect: 'Logs of the last 14 days stay.' },
		{ id: 'packages', label: 'Package cache', mb: 310, detail: 'Downloaded update files that are already installed.', effect: 'They are downloaded again only when needed.' }
	]
});

export const sizeOf = (mb: number) => (mb === 0 ? '0 MB' : mb >= 1024 ? `${(mb / 1024).toFixed(1)} GB` : `${Math.round(mb)} MB`);
export const freeTotal = () => free.items.reduce((a, i) => a + i.mb, 0);
export const item = (id: string) => free.items.find((i) => i.id === id)!;

export const DISK_GB = 40;
/** What is kept, in GB. */
export const KEPT = [
	{ name: 'Apps and their data', gb: 11.4 },
	{ name: 'Databases', gb: 4.2 },
	{ name: 'System', gb: 5.0 }
];

export const FOLDERS = [
	{ app: 'shop / web', path: 'volume shop-web-uploads', size: '6.1 GB' },
	{ app: 'shop / db', path: 'volume shop-db-data', size: '3.4 GB' },
	{ app: 'blog / app', path: 'volume blog-content', size: '2.2 GB' },
	{ app: 'stats / umami', path: 'volume stats-db-data', size: '812 MB' },
	{ app: 'shop / api', path: 'volume shop-api-files', size: '240 MB' }
];
