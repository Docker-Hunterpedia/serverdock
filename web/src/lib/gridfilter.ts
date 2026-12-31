// Search, type and order of the services of a project (plan 0051 D2). Pure, so node can test it.
import type { Service } from './services';

export type Type = 'all' | 'app' | 'data';
export type Sort = 'recent' | 'name' | 'state';
/** What needs a look comes first. */
const ORDER = ['missing', 'stop_failed', 'start_failed', 'exited', 'restarting', 'unknown', 'not_deployed', 'stopping', 'starting', 'running', 'published', 'stopped', 'moved'];

const last = (s: Service) => Date.parse(s.last_deploy?.created_at ?? '') || 0;

export function filterServices(list: Service[], q: string, type: Type, sort: Sort): Service[] {
	const want = q.trim().toLowerCase();
	return list
		.filter((s) => !want || [s.name, s.image_ref, s.state.replace('_', ' '), ...(s.domains ?? []).flatMap((d) => [d.name, d.unicode])].join(' ').toLowerCase().includes(want))
		.filter((s) => type === 'all' || (type === 'data') === !!s.database)
		.toSorted((a, b) => (sort === 'name' ? 0 : sort === 'state' ? ORDER.indexOf(a.state) - ORDER.indexOf(b.state) : last(b) - last(a)) || a.name.localeCompare(b.name));
}

/** A card with a red border: what it says in words beside it is the reason. */
export const hasFailed = (s: Pick<Service, 'state' | 'last_deploy'>) => s.last_deploy?.status === 'failed' || ['missing', 'exited', 'stop_failed', 'start_failed'].includes(s.state);

const ENGINES: Record<string, string> = { postgres: 'Postgres', mysql: 'MySQL', mariadb: 'MariaDB', mongo: 'MongoDB', redis: 'Redis', valkey: 'Valkey' };
/** "Postgres 17" from the image of a database; "Database" when the image does not say. */
export function engineOf(image: string): string {
	const [repo, tag = ''] = image.split('@')[0].split('/').pop()!.split(':');
	const name = ENGINES[repo];
	if (!name) return 'Database';
	const major = /^\d+/.exec(tag)?.[0];
	return major ? `${name} ${major}` : name;
}
