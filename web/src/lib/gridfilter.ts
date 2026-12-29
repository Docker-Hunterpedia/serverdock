// Search, type and order of the services of a project (plan 0051 D2). Pure, so node can test it.
import type { Service } from './services';

export type Type = 'all' | 'app' | 'data';
export type Sort = 'recent' | 'name' | 'state';
/** What needs a look comes first. */
const ORDER = ['missing', 'exited', 'restarting', 'unknown', 'not_deployed', 'running', 'published', 'moved'];

const last = (s: Service) => Date.parse(s.last_deploy?.created_at ?? '') || 0;

export function filterServices(list: Service[], q: string, type: Type, sort: Sort): Service[] {
	const want = q.trim().toLowerCase();
	return list
		.filter((s) => !want || [s.name, s.image_ref, s.state.replace('_', ' '), ...(s.domains ?? []).flatMap((d) => [d.name, d.unicode])].join(' ').toLowerCase().includes(want))
		.filter((s) => type === 'all' || (type === 'data') === !!s.database)
		.toSorted((a, b) => (sort === 'name' ? 0 : sort === 'state' ? ORDER.indexOf(a.state) - ORDER.indexOf(b.state) : last(b) - last(a)) || a.name.localeCompare(b.name));
}
