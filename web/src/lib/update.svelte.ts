// What the shell knows about a newer ServerDock (plan 0054 D9): the one read of system.maintenance, and the one update
// dialog that the top bar and Settings > Updates open. No timer: it is read when the shell loads and when a page reads it.
import { runAction } from './api';
import type { components } from './api-types';

export type Maintenance = components['schemas']['SystemMaintenanceOutput'];

export const updateState = $state({
	newer: false,
	latest: '',
	/** Opens the update dialog; the shell sets it. `closed` runs when the dialog is closed. */
	open: (_closed?: () => unknown): void => {}
});

let flying: Promise<Maintenance> | undefined;

export function getMaintenance(signal?: AbortSignal): Promise<Maintenance> {
	const p = runAction<Maintenance>('system.maintenance', {}, signal).then((m) => {
		updateState.newer = !!m.update?.newer;
		updateState.latest = m.update?.latest ?? '';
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
