// Preview only (3D, status pages): the editor and the public page read the same pages.
export const STAGES = ['Investigating', 'Found the cause', 'Watching the fix', 'Resolved'] as const;
export type Stage = (typeof STAGES)[number];
export type Note = { when: string; stage: Stage; text: string };
export type Incident = { id: number; title: string; notes: Note[] };
export type Maintenance = { id: number; title: string; when: string; text: string };
export type Item = { check: string; label: string; show: boolean; address: boolean };
export type Group = { name: string; items: Item[] };
export type StatusPage = { id: string; title: string; domain: string; dns: 'unchecked' | 'ok' | 'wrong'; published: boolean; groups: Group[]; incidents: Incident[]; maintenance: Maintenance[] };

export const status = $state({
	pages: [
		{
			id: 'shop',
			title: 'Example Shop status',
			domain: 'status.example.com',
			dns: 'unchecked',
			published: false,
			groups: [
				{ name: 'Shop', items: [{ check: 'shop', label: 'Web shop', show: true, address: true }, { check: 'api', label: 'Ordering', show: true, address: false }, { check: 'internal', label: 'Database', show: false, address: false }] },
				{ name: 'Blog', items: [{ check: 'blog', label: 'Blog', show: true, address: false }] }
			],
			incidents: [
				{ id: 1, title: 'Ordering was slow', notes: [{ when: '12 days ago, 15:20', stage: 'Resolved', text: 'Ordering is fast again.' }, { when: '12 days ago, 14:55', stage: 'Investigating', text: 'Some orders take longer than usual.' }] }
			],
			maintenance: [{ id: 1, title: 'System updates', when: 'Sunday 02:00 to 03:00 (Europe/Berlin)', text: 'The shop may be away for a few minutes.' }]
		},
		{ id: 'team', title: 'Team tools', domain: '', dns: 'unchecked', published: false, groups: [{ name: 'Tools', items: [{ check: 'blog', label: 'Blog', show: true, address: false }] }], incidents: [], maintenance: [] }
	] as StatusPage[]
});

export const open = (p: StatusPage) => p.incidents.filter((i) => i.notes[0].stage !== 'Resolved');
