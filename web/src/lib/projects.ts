// The projects of the home page: the services by project, a project's environments (staging, previews) counted in it.
import { isDeploying, type Row } from './serviceslist';

type Svc = Row & { environment?: string; environment_of?: string; server?: string };
export type Project<T extends Svc = Svc> = {
	name: string;
	/** A label; '' when it has none. */
	title: string;
	/** The services of production; when it has none, those of the environments. */
	services: T[];
	/** Every service with its environments', as <project>/<service>. */
	refs: string[];
	total: number;
	environments: number;
	deploying: number;
	bad: number;
	server: string;
	/** The newest deploy of the project, as an ISO time. */
	last: string;
};

const deployedAt = (s: Svc) => {
	const d = s.last_deploy as { finished_at?: string | null; created_at?: string } | null | undefined;
	return d?.finished_at || d?.created_at || '';
};

type Ref = { name: string; environment_of?: string; title?: string };

/** `refs` are the projects themselves: they add those with no service yet, the empty environments and the titles. */
export function groupProjects<T extends Svc>(services: T[], attention: (s: T) => boolean, refs: Ref[] = []): Project<T>[] {
	const by = new Map<string, T[]>();
	for (const s of services) {
		const name = s.environment_of || s.project;
		by.set(name, [...(by.get(name) ?? []), s]);
	}
	for (const r of refs) {
		const name = r.environment_of || r.name;
		if (!by.has(name)) by.set(name, []);
	}
	return [...by.entries()]
		.map(([name, all]) => {
			const own = all.filter((s) => s.project === name);
			return {
				name,
				title: refs.find((r) => r.name === name)?.title ?? '',
				services: own.length ? own : all,
				refs: all.map((s) => `${s.project}/${s.name}`),
				total: all.length,
				environments: new Set([...all.map((s) => s.project), ...refs.filter((r) => (r.environment_of || r.name) === name).map((r) => r.name)]).size,
				deploying: all.filter(isDeploying).length,
				bad: all.filter(attention).length,
				server: all[0]?.server ?? 'local',
				last: all.map(deployedAt).sort().at(-1) ?? ''
			};
		})
		.sort((a, b) => (a.name < b.name ? -1 : 1));
}
