// Preview only: backups of ServerDock to restore from.
export const BACKUPS = {
	s3: [
		{ id: 's3-1', when: 'Today, 03:00', size: '4.2 MB', version: '0.2.0' },
		{ id: 's3-2', when: 'Yesterday, 03:00', size: '4.1 MB', version: '0.2.0' },
		{ id: 's3-3', when: '20 December, 03:00', size: '3.8 MB', version: '0.2.0' }
	],
	server: [
		{ id: 'srv-1', when: 'Today, 03:00', size: '4.2 MB', version: '0.2.0' },
		{ id: 'srv-2', when: '26 December, before the update', size: '4.0 MB', version: '0.1.1' }
	]
};

export const REHEARSAL = {
	change: ['3 projects and 8 services go back to how they were then.', '2 domains get their earlier settings.', '1 account added since then is removed.', 'Your apps’ files and databases are not changed.'],
	gone: [{ name: 'blog / newsletter', why: 'Added after this backup. It keeps running, but ServerDock no longer manages it.' }],
	back: [{ name: 'shop / old-admin', why: 'Deleted after this backup. It returns as a stopped service.' }]
};
