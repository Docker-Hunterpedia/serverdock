// Preview only (phase 3, C4): lock files of example apps. Off until somebody turns an app on.
export type Severity = 'Critical' | 'High' | 'Medium' | 'Low';
export type Found = { pkg: string; installed: string; fixed: string; severity: Severity; id: string; what: string };
export type DepApp = { name: string; lock?: string; deploy: number; on: boolean; found: Found[] };

export const deps = $state({
	apps: [
		{
			name: 'shop / web',
			lock: 'package-lock.json',
			deploy: 42,
			on: false,
			found: [
				{ pkg: 'minimist', installed: '1.2.5', fixed: '1.2.6', severity: 'Critical', id: 'CVE-2021-44906', what: 'Crafted input can change how other parts of the program behave.' },
				{ pkg: 'lodash', installed: '4.17.20', fixed: '4.17.21', severity: 'High', id: 'CVE-2021-23337', what: 'Text passed to its template function can run as code.' }
			]
		},
		{ name: 'blog / web', lock: 'composer.lock', deploy: 17, on: false, found: [{ pkg: 'example/markdown', installed: '2.1.0', fixed: '2.1.4', severity: 'Medium', id: 'CVE-2026-00007', what: 'A crafted comment can add a script to a page.' }] },
		{ name: 'internal / api', lock: 'requirements.txt', deploy: 8, on: false, found: [] },
		{ name: 'internal / worker', deploy: 5, on: false, found: [] }
	] as DepApp[]
});

export const question = (a: DepApp) =>
	[
		`My app uses these packages with known security problems (from ${a.lock}):`,
		...a.found.map((f) => `- ${f.pkg} ${f.installed}: ${f.id}, fixed in ${f.fixed}`),
		'How do I update them safely, and what could break?'
	].join('\n');
