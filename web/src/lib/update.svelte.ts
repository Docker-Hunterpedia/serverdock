// What the shell knows about a newer ServerDock (plan 0054 D9): the one read of system.maintenance, and the one update
// dialog that the top bar and Settings > Updates open. No timer of its own: it is read when the shell loads, when a page reads
// it, and when the footer's status poll shows that another version answers than before (sawVersion).
import { runAction } from './api';
import type { components } from './api-types';

export type Maintenance = components['schemas']['SystemMaintenanceOutput'];

export const updateState = $state({
	newer: false,
	latest: '',
	/** The running version and the update job of the last read: a page that shows an older read reads again. */
	read: '',
	/** Opens the update dialog; the shell sets it. `closed` runs when the dialog is closed. */
	open: (_closed?: () => unknown): void => {}
});

let flying: Promise<Maintenance> | undefined;
let running = '';
let busy = false;
let seen = '';

export const readOf = (m: Maintenance) => `${m.update?.current} ${m.update?.job?.id ?? ''} ${m.update?.job?.state ?? ''}`;

export function getMaintenance(signal?: AbortSignal): Promise<Maintenance> {
	const p = runAction<Maintenance>('system.maintenance', {}, signal).then((m) => {
		updateState.newer = !!m.update?.newer;
		updateState.latest = m.update?.latest ?? '';
		updateState.read = readOf(m);
		running = m.update?.current ?? '';
		busy = m.update?.job?.state === 'queued' || m.update?.job?.state === 'running';
		return m;
	});
	flying = p;
	const done = () => {
		if (flying === p) flying = undefined;
	};
	p.then(done, done);
	return p;
}

/** The shell's read: a page that is already asking is asked with, so a load asks once. */
export const glanceAtUpdate = () => void (flying ?? getMaintenance()).catch(() => {});

/**
 * The version the status poll was just answered by. A page that was open over an update (this one's, or one started
 * elsewhere) must not go on calling the old version the running one: it reads again when the version changes, and
 * while the last read saw an update that had not ended. A page that never read (a member's) asks nothing.
 */
export function sawVersion(v: string) {
	const before = seen || running;
	seen = v;
	if (running && (busy || before !== v)) glanceAtUpdate();
}
