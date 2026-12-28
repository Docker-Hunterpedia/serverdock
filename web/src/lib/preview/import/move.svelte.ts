// Preview only (import, phase 3): the one example move that the pages of /preview/import share. It is kept in the
// browser session, so a reload or a later visit finds it again. Nothing calls the API.
import { preview } from '../flags.svelte';
import { APPS, GROUPS, OUTSIDE, SERVICES, type App } from './data';

export type Copy = { step: number; failed: boolean; tried: boolean };

const fresh = () => ({
	where: 'here' as 'here' | 'other',
	from: 'dokploy' as 'dokploy' | 'coolify' | 'serverdock',
	records: false,
	unknownVersion: false,
	smallServer: false,
	chosen: Object.fromEntries(APPS.map((a) => [a.id, true])) as Record<string, boolean>,
	/** The domain of the service that stays outside: ServerDock serves it, or it may stop. */
	outside: 'serve' as 'serve' | 'stop',
	/** Preview: the old container does not answer ServerDock. */
	unreachable: false,
	order: GROUPS.map((g) => g.id),
	env: 'production',
	names: {} as Record<string, string>,
	server: 'local',
	git: false,
	payment: '',
	workerImage: '',
	registry: false,
	stripOk: false,
	testVars: false,
	copying: false,
	copy: {} as Record<string, Copy>,
	checked: {} as Record<string, boolean>,
	switched: {} as Record<string, boolean>,
	dns: {} as Record<string, boolean>,
	handed: false
});

const KEY = 'sd-preview-import';
function load() {
	try {
		const saved = sessionStorage.getItem(KEY);
		if (saved) return { ...fresh(), ...JSON.parse(saved), copying: false };
	} catch {
		/* private mode: the move lives as long as the page */
	}
	return fresh();
}
export const move: ReturnType<typeof fresh> = $state(load());
export function save() {
	try {
		sessionStorage.setItem(KEY, JSON.stringify(move));
	} catch {
		/* see load() */
	}
}

export const product = () => (move.from === 'coolify' ? 'Coolify' : move.from === 'serverdock' ? 'ServerDock' : 'Dokploy');
export const version = () => (move.from === 'coolify' ? '4.7' : move.from === 'serverdock' ? '0.2.1' : '0.32');

export const chosenApps = () => APPS.filter((a) => move.chosen[a.id]);
export const chosenGroups = () => move.order.filter((id) => chosenApps().some((a) => a.group === id)).map((id) => GROUPS.find((g) => g.id === id)!);
export const appsOf = (group: string) => chosenApps().filter((a) => a.group === group);
/** On the same server the old proxy is told by ServerDock. On another server a person moves DNS, after the data. */
export const served = (domain: string, group: string) => !!move.switched[group] && (move.where === 'here' || !!move.dns[domain]);
export const onDock = (group: string) => !!move.switched[group] && appsOf(group).flatMap((a) => a.domains).every((d) => served(d, group));
export const switchedCount = () => chosenApps().filter((a) => onDock(a.group)).length;
export const allSwitched = () => chosenApps().length > 0 && switchedCount() === chosenApps().length;
export const chosenDomains = () => chosenApps().flatMap((a) => a.domains);
export const leftDomains = () => APPS.filter((a) => !move.chosen[a.id]).flatMap((a) => a.domains);
/** Domains the person lets stop: apps left unticked, and the outside one if they said so. */
export const droppedDomains = () => (move.where === 'here' ? [...leftDomains(), ...(move.outside === 'stop' ? [OUTSIDE.domain] : [])] : []);
/** ServerDock serves the outside domain from the old container. */
export const servesOutside = () => move.where === 'here' && move.outside === 'serve' && !move.unreachable;
export const copied = (a: App) => (move.copy[a.id]?.step ?? 0) >= 4;
export const allCopied = () => chosenApps().every(copied);
export const domainsOf = (ids: string[]) => SERVICES.filter((s) => ids.includes(s.id)).flatMap((s) => s.domains);

export type Need = 'git' | 'payment' | 'worker' | 'strip' | 'registry';
export function needs(): Need[] {
	const c = move.chosen;
	const list: Need[] = [];
	if (c['shop/web'] || c['shop/api'] || c['shop/worker']) list.push('git');
	if (c['shop/api']) list.push('payment');
	if (c['shop/worker']) list.push('worker');
	if (c['tools/files']) list.push('strip');
	if (c['crm/app']) list.push('registry');
	return list;
}
export function answered(n: Need) {
	if (n === 'git') return move.git;
	if (n === 'payment') return !!move.payment.trim();
	if (n === 'worker') return !!move.workerImage.trim();
	if (n === 'strip') return move.stripOk;
	return move.registry;
}
export function answerAll() {
	move.git = true;
	move.payment ||= 'example-key';
	move.workerImage ||= 'registry.example.com/shop/worker:1.4';
	move.stripOk = true;
	move.registry = true;
	save();
}

/* ---- the copy: one app after the other, so it goes on while another page is open ---- */
let timer: ReturnType<typeof setTimeout> | undefined;
function tick() {
	const next = chosenApps()
		.sort((a, b) => move.order.indexOf(a.group) - move.order.indexOf(b.group))
		.find((a) => !copied(a) && !move.copy[a.id]?.failed);
	if (!next) {
		move.copying = false;
		save();
		return;
	}
	const c = (move.copy[next.id] ??= { step: 0, failed: false, tried: false });
	// A stopped app is made and filled, not started.
	if (!next.running && c.step >= 1) c.step = 4;
	else if (next.id === 'tools/files' && !c.tried && c.step === 3) c.failed = true;
	else c.step++;
	save();
	timer = setTimeout(tick, 320);
}
export function startCopy() {
	clearTimeout(timer);
	move.copying = true;
	tick();
}
export function retry(id: string) {
	move.copy[id] = { step: 1, failed: false, tried: true };
	startCopy();
}

/* ---- jumping to a step or a state ---- */
export function startOver() {
	clearTimeout(timer);
	Object.assign(move, fresh());
	preview.fail = false;
	save();
}
const done = (): Copy => ({ step: 4, failed: false, tried: true });
/** ?from= &where= &records= &version= &server= &old= &state= on any page of the move. */
export function preset(q: Pick<URLSearchParams, 'get' | 'has'>) {
	const state = q.get('state');
	if (state) {
		const keep = { where: move.where, from: move.from };
		startOver();
		Object.assign(move, keep, { records: true });
		if (state === 'chosen') answerAll();
		if (['copied', 'half', 'switched', 'done'].includes(state)) {
			answerAll();
			for (const a of chosenApps()) move.copy[a.id] = done();
		}
		if (state === 'copyfail') {
			answerAll();
			for (const a of chosenApps()) move.copy[a.id] = a.id === 'tools/files' ? { step: 3, failed: true, tried: false } : done();
		}
		if (state === 'half') for (const id of ['shop', 'blog']) move.switched[id] = true;
		if (state === 'switched' || state === 'done') for (const g of chosenGroups()) move.switched[g.id] = true;
		if (state === 'done') move.handed = true;
		for (const a of chosenApps()) if (move.switched[a.group]) for (const d of a.domains) move.dns[d] = true;
	}
	const from = q.get('from');
	if (from === 'dokploy' || from === 'coolify' || from === 'serverdock') move.from = from;
	const where = q.get('where');
	if (where === 'here' || where === 'other') move.where = where;
	if (q.has('records')) move.records = q.get('records') === 'read';
	if (q.has('version')) {
		move.unknownVersion = q.get('version') === 'unknown';
		if (move.unknownVersion) move.records = false;
	}
	if (q.has('old')) move.unreachable = q.get('old') === 'unreachable';
	if (q.has('server')) move.smallServer = q.get('server') === 'small';
	save();
}
