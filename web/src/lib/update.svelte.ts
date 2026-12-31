// What the shell knows about a newer ServerDock (plan 0054 D9): the one read of system.maintenance, and the one update
// dialog that the top bar and Settings > Updates open. No timer of its own: it is read when the shell loads, when a page reads
// it, and when the footer's status poll shows that another version answers than before (sawVersion).
import { tick } from 'svelte';
import { runAction } from './api';
import { can } from './me.svelte';
import type { components } from './api-types';

export type Maintenance = components['schemas']['SystemMaintenanceOutput'];

export const updateState = $state({
	newer: false,
	latest: '',
	/** The newest answer of system.maintenance: a page that shows an older one takes this one, without asking again. */
	last: undefined as Maintenance | undefined,
	/** Opens the update dialog; the shell sets it. `closed` runs when the dialog is closed. */
	open: (_closed?: () => unknown): void => {}
});

/**
 * For a change the person did not ask for: when it takes away the control that had the focus, the page's heading gets it
 * instead of the body. Call it before the change is shown; it never moves focus otherwise.
 */
export function keepFocus() {
	const had = document.activeElement;
	if (!had || had === document.body) return;
	void tick().then(() => {
		if (!had.isConnected && document.activeElement === document.body) document.querySelector<HTMLElement>('#main h1[tabindex="-1"]')?.focus();
	});
}

let flying: Promise<Maintenance> | undefined;
let running = '';
let busy = false;

export function getMaintenance(signal?: AbortSignal): Promise<Maintenance> {
	const p = runAction<Maintenance>('system.maintenance', {}, signal).then((m) => {
		updateState.newer = !!m.update?.newer;
		updateState.latest = m.update?.latest ?? '';
		updateState.last = m;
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
 * while the last read saw an update that had not ended. It compares with what was last read, so a read that failed is
 * tried again at the next poll. A page that never read, or a member who signed in after an administrator, asks nothing.
 */
export function sawVersion(v: string) {
	if (running && can('system.maintenance') && (busy || running !== v)) glanceAtUpdate();
}
