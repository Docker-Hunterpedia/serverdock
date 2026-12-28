// Preview only (3D, rolling update): the servers, the plan and a run that advances on a timer.
import { preview } from '../flags.svelte';

export type Server = { id: string; name: string; system: string; updates: number; security: number; restart: boolean; checked: string };
export const SERVERS: Server[] = [
	{ id: 'local', name: 'This server', system: 'Ubuntu 24.04', updates: 7, security: 2, restart: true, checked: 'Today 08:10' },
	{ id: 'web1', name: 'web1', system: 'Ubuntu 24.04', updates: 9, security: 3, restart: true, checked: 'Today 08:11' },
	{ id: 'web2', name: 'web2', system: 'Debian 12', updates: 5, security: 1, restart: true, checked: 'Today 08:11' },
	{ id: 'db1', name: 'db1', system: 'Ubuntu 22.04', updates: 3, security: 0, restart: false, checked: 'Today 08:12' }
];
export const byId = (id: string) => SERVERS.find((s) => s.id === id)!;

export const DAYS = ['Saturday', 'Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday'];
export const ZONES = ['Europe/Berlin', 'UTC', 'America/New_York', 'Asia/Dubai'];

export const plan = $state({ chosen: ['local', 'web1', 'web2', 'db1'], first: 'web1', batch: 2, restart: true, window: false, day: 'Sunday', from: 2, to: 5, zone: 'Europe/Berlin', docker: false });

export const hour = (h: number) => `${String(h).padStart(2, '0')}:00`;
export const windowText = () => `${plan.day} ${hour(plan.from)} to ${hour(plan.to)}, ${plan.zone}`;

/** The chosen servers as groups: the try-out server, then a few at a time, the panel's own last and alone. */
export function groups(): string[][] {
	const remote = SERVERS.map((s) => s.id).filter((id) => id !== 'local' && plan.chosen.includes(id));
	const first = remote.includes(plan.first) ? plan.first : remote[0];
	const out: string[][] = first ? [[first]] : [];
	const rest = remote.filter((id) => id !== first);
	for (let i = 0; i < rest.length; i += plan.batch) out.push(rest.slice(i, i + plan.batch));
	if (plan.chosen.includes('local')) out.push(['local']);
	return out;
}

export type State = 'Waiting' | 'Updating' | 'Restarting' | 'Checking' | 'Done' | 'Failed' | 'Not started' | 'Not touched';
export type Row = { id: string; state: State; at: number; checks: number };
export type Phase = 'plan' | 'scheduled' | 'running' | 'stopping' | 'stopped' | 'failed' | 'done';

export const run = $state({ phase: 'plan' as Phase, rows: [] as Row[], queue: [] as string[][], retried: false, failed: '' });

let timer: ReturnType<typeof setTimeout> | undefined;
const row = (id: string) => run.rows.find((r) => r.id === id)!;
const busy = (r: Row) => r.state === 'Updating' || r.state === 'Restarting' || r.state === 'Checking';
export const restarts = (id: string) => plan.restart && byId(id).restart;
export const checksFor = (id: string) => [
	id === 'local' ? 'ServerDock answers' : 'Its agent answers',
	...(restarts(id) ? ['It really restarted'] : []),
	'Its services run',
	'Uptime checks are green'
];

export function schedule() {
	const g = groups();
	run.queue = g;
	run.rows = g.flat().map((id) => ({ id, state: 'Waiting', at: 0, checks: 0 }));
	run.retried = false;
	run.failed = '';
	run.phase = plan.window ? 'scheduled' : 'running';
	if (run.phase === 'running') startGroup();
}
export function startNow() {
	run.phase = 'running';
	startGroup();
}
function startGroup() {
	clearTimeout(timer);
	const next = run.queue.shift();
	if (!next) return void (run.phase = 'done');
	for (const id of next) Object.assign(row(id), { state: 'Updating', at: 0, checks: 0 });
	timer = setTimeout(tick, 1100);
}
function tick() {
	// The second server in the order fails, so that one is done before it and others are still waiting.
	const bad = preview.fail && !run.retried ? run.rows[Math.min(1, run.rows.length - 1)]?.id : '';
	for (const r of run.rows.filter(busy)) {
		if (r.state === 'Updating' && ++r.at >= 2) r.state = restarts(r.id) ? 'Restarting' : 'Checking';
		else if (r.state === 'Restarting' && ++r.at >= 4) r.state = 'Checking';
		else if (r.state === 'Checking') {
			if (r.id === bad && r.checks === checksFor(r.id).length - 1) {
				r.state = 'Failed';
				run.failed = r.id;
			} else if (++r.checks >= checksFor(r.id).length) r.state = 'Done';
		}
	}
	if (run.rows.some(busy)) return void (timer = setTimeout(tick, 1100));
	if (run.failed) return halt('failed', 'Not touched');
	if (run.phase === 'stopping') return run.queue.length ? halt('stopped', 'Not started') : void (run.phase = 'done');
	startGroup();
}
function halt(phase: Phase, rest: State) {
	for (const r of run.rows) if (r.state === 'Waiting') r.state = rest;
	run.phase = phase;
}
export function stop() {
	run.phase = 'stopping';
}
/** After a failure: the servers still to do wait again. */
function resume() {
	const left = new Set(run.queue.flat());
	for (const r of run.rows) if (left.has(r.id)) r.state = 'Waiting';
	run.failed = '';
	run.phase = 'running';
}
export function retry() {
	const id = run.failed;
	run.retried = true;
	resume();
	run.queue.unshift([id]);
	startGroup();
}
export function skip() {
	run.retried = true;
	resume();
	startGroup();
}
export function reset() {
	clearTimeout(timer);
	run.phase = 'plan';
	run.rows = [];
	run.queue = [];
}
