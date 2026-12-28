// Preview only (project page, phase 3): the example project "shop" and what the buttons do to it. Nothing calls the API.

export type Kind = 'git' | 'image' | 'worker' | 'database' | 'cache';
export type State = 'running' | 'deploying' | 'restarting' | 'stopped' | 'failed';
export type Service = {
	name: string;
	kind: Kind;
	type: string;
	source: string;
	port: number;
	domains: { name: string; on: boolean; checked: string }[];
	state: State;
	deploy: number;
	/** Minutes before the page was opened. */
	ago: number;
	uses: string[];
};
export type Network = { name: string; members: string[]; noInternet: boolean };
export type Variable = { name: string; value: string; usedBy: string[] };

const s = (name: string, kind: Kind, type: string, source: string, port: number, domain: string, state: State, deploy: number, ago: number, uses: string[]): Service => ({
	name,
	kind,
	type,
	source,
	port,
	domains: domain ? [{ name: domain, on: true, checked: '' }] : [],
	state,
	deploy,
	ago,
	uses
});

const production = () => [
	s('web', 'git', 'Built from Git', 'github.com/example/shop-web', 3000, 'shop.example.com', 'running', 18, 140, ['api']),
	s('api', 'image', 'Image shop/api:2.4', 'ghcr.io/example/shop-api:2.4', 8080, 'api.shop.example.com', 'running', 31, 35, ['db', 'cache']),
	s('worker', 'worker', 'Image shop/api:2.4', 'ghcr.io/example/shop-api:2.4', 0, '', 'running', 12, 35, ['db', 'cache']),
	s('db', 'database', 'Postgres 17', 'postgres:17', 5432, '', 'running', 3, 8700, []),
	s('cache', 'cache', 'Redis 8', 'redis:8', 6379, '', 'running', 2, 8700, []),
	s('mailer', 'image', 'Image shop/mailer:1.1', 'ghcr.io/example/shop-mailer:1.1', 2525, '', 'failed', 7, 12, [])
];
const staging = () => {
	const all = production().filter((x) => ['web', 'api', 'db'].includes(x.name));
	all[0].domains = [{ name: 'staging.shop.example.com', on: true, checked: '' }];
	all[1].domains = [{ name: 'api.staging.shop.example.com', on: true, checked: '' }];
	all[1].uses = ['db'];
	all.forEach((x) => (x.ago += 1440));
	return all;
};

export const shop = $state({
	name: 'shop',
	description: 'The online shop: website, API and background work.',
	env: 'production',
	defaultEnv: 'production',
	environments: { production: production(), staging: staging() } as Record<string, Service[]>,
	networks: [
		{ name: 'frontend', members: ['web', 'api'], noInternet: false },
		{ name: 'database', members: ['api', 'worker', 'db', 'cache'], noInternet: false }
	] as Network[],
	/** The network both "shop" and "blog" have joined. */
	shared: { name: 'company-db', members: ['db'], other: ['wordpress', 'reports'] },
	showNetworks: false,
	projectVars: [
		{ name: 'APP_URL', value: 'https://shop.example.com', usedBy: ['web', 'api'] },
		{ name: 'MAIL_FROM', value: 'hello@shop.example.com', usedBy: ['mailer'] },
		{ name: 'SESSION_SECRET', value: 'example-only-not-a-secret', usedBy: ['api'] }
	] as Variable[],
	envVars: [
		{ name: 'DATABASE_URL', value: 'postgres://shop:example@db:5432/shop', usedBy: ['api', 'worker'] },
		{ name: 'REDIS_URL', value: 'redis://cache:6379', usedBy: ['api', 'worker'] },
		{ name: 'LOG_LEVEL', value: 'info', usedBy: ['api'] }
	] as Variable[],
	/** Services that run with older values of the variables. */
	stale: ['api', 'worker'] as string[],
	message: ''
});

export const services = () => shop.environments[shop.env] ?? [];
export const find = (name: string) => services().find((x) => x.name === name);

let clear: ReturnType<typeof setTimeout>;
export function say(message: string) {
	clearTimeout(clear);
	shop.message = message;
	clear = setTimeout(() => (shop.message = ''), 5000);
}

export function ago(min: number): string {
	if (min < 1) return 'just now';
	if (min < 60) return `${Math.round(min)} min ago`;
	if (min < 1440) return `${Math.round(min / 60)} h ago`;
	return `${Math.round(min / 1440)} days ago`;
}
export const STATE_WORD: Record<State, string> = { running: 'Running', deploying: 'Deploying', restarting: 'Restarting', stopped: 'Stopped', failed: 'Failed' };
export const deployLine = (x: Service) =>
	x.state === 'deploying' ? `Deploy #${x.deploy} in progress` : `Deploy #${x.deploy} ${x.state === 'failed' ? 'failed' : 'succeeded'} ${ago(x.ago)}`;

export function deploy(name: string) {
	const x = find(name);
	if (!x || x.state === 'deploying') return;
	x.deploy++;
	x.state = 'deploying';
	say(`Deploying ${name}.`);
	setTimeout(() => {
		x.state = 'running';
		x.ago = 0;
		shop.stale = shop.stale.filter((n) => n !== name);
		say(`${name} is running.`);
	}, 3500);
}
export function restart(name: string) {
	const x = find(name);
	if (!x) return;
	x.state = 'restarting';
	say(`Restarting ${name}.`);
	setTimeout(() => {
		x.state = 'running';
		say(`${name} is running.`);
	}, 2000);
}
export function stop(name: string) {
	const x = find(name);
	if (!x) return;
	x.state = 'stopped';
	say(`${name} is stopped.`);
}
export function remove(name: string) {
	shop.environments[shop.env] = services().filter((x) => x.name !== name);
	for (const x of services()) x.uses = x.uses.filter((u) => u !== name);
	for (const n of shop.networks) n.members = n.members.filter((m) => m !== name);
	shop.shared.members = shop.shared.members.filter((m) => m !== name);
	for (const v of [...shop.projectVars, ...shop.envVars]) v.usedBy = v.usedBy.filter((m) => m !== name);
	shop.stale = shop.stale.filter((n) => n !== name);
	say(`${name} is deleted.`);
}
export function add(name: string, kind: Kind, type: string) {
	services().push(s(name, kind, type, '', kind === 'database' ? 5432 : 3000, '', 'stopped', 0, 0, []));
	say(`${name} is added. It is not deployed yet.`);
}

// ---- networks -------------------------------------------------------------

export const networksOf = (name: string) => shop.networks.filter((n) => n.members.includes(name));
/** Why one service of shop reaches another, or "" when it cannot. A service in no network of its own stays in the project network. */
export function via(a: string, b: string): string {
	const [x, y] = [networksOf(a), networksOf(b)];
	const both = x.find((n) => y.includes(n));
	if (both) return both.name;
	return !x.length && !y.length ? 'Project network' : '';
}
