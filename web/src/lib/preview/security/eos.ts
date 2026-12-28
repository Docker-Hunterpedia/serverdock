// Preview only (phase 3, C2). The dates are those of endoflife.date; "today" is 28 December 2026.
export type Support = 'Supported' | 'Ends soon' | 'Ended' | 'Unknown';
export type Item = {
	what: string;
	kind: 'System' | 'Docker' | 'Database' | 'Runtime';
	version: string;
	usedBy: string;
	ends?: string;
	state: Support;
	/** "Ends in 4 months" for a state of "Ends soon". */
	soon?: string;
	/** An app's own runtime is upgraded in the app; the rest has steps to read. */
	app?: boolean;
	steps?: string[];
};

export const ITEMS: Item[] = [
	{ what: 'Node.js', kind: 'Runtime', version: '20', usedBy: 'shop / web', ends: '30 April 2026', state: 'Ended', app: true },
	{ what: 'PostgreSQL', kind: 'Database', version: '14', usedBy: 'blog / db', ends: '12 November 2026', state: 'Ended', steps: ['Back up the database and check that the backup opens.', 'Create a PostgreSQL 17 database beside it.', 'Load the data, point the app at the new one and test.', 'Keep the old database until you are sure.'] },
	{ what: 'Docker Engine', kind: 'Docker', version: '28', usedBy: 'web1', ends: '13 May 2026', state: 'Ended', steps: ['Open web1, then Updates.', 'Docker comes from its own package source: install its newer version there.', 'Every app on web1 restarts, so pick a quiet hour.'] },
	{ what: 'PHP', kind: 'Runtime', version: '8.2', usedBy: 'blog / web', ends: '31 December 2026', state: 'Ends soon', soon: 'Ends in 3 days', app: true },
	{ what: 'Node.js', kind: 'Runtime', version: '22', usedBy: 'internal / api', ends: '30 April 2027', state: 'Ends soon', soon: 'Ends in 4 months', app: true },
	{ what: 'PostgreSQL', kind: 'Database', version: '15', usedBy: 'shop / db', ends: '11 November 2027', state: 'Ends soon', soon: 'Ends in 10 months', steps: ['Back up the database and check that the backup opens.', 'Create a PostgreSQL 17 database beside it.', 'Load the data, point the app at the new one and test.', 'Keep the old database until you are sure.'] },
	{ what: 'Ubuntu', kind: 'System', version: '24.04', usedBy: 'This server, web1', ends: '31 May 2029', state: 'Supported' },
	{ what: 'Docker Engine', kind: 'Docker', version: '29', usedBy: 'This server', state: 'Supported' },
	{ what: 'Custom image', kind: 'Runtime', version: 'Not known', usedBy: 'internal / worker', state: 'Unknown', app: true }
];
export const past = () => ITEMS.filter((i) => i.state === 'Ended').length;
