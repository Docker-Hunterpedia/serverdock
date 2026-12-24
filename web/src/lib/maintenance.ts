// State backups and self-update (plan 0010): the view models of Settings > Backups and Settings > Updates and the
// Overview's needs-attention entries. Pure functions plus the action calls; every server string is shown as text.
import { runAction, withStepUp } from './api';
import type { components } from './api-types';
import type { IconName } from './mark';

type Schemas = components['schemas'];
export type Maintenance = Schemas['SystemMaintenanceOutput'];
export type Attention = Maintenance['attention'][number];
export type SetPassphraseResult = Schemas['StateSetPassphraseOutput'];

export const getMaintenance = (signal?: AbortSignal) => runAction<Maintenance>('system.maintenance', {}, signal);
export const setPassphrase = (passphrase: string, acceptWeak: boolean) =>
	withStepUp(() => runAction<SetPassphraseResult>('state.set_passphrase', acceptWeak ? { passphrase, accept_weak: true } : { passphrase }));
export const setTask = (task: 'update_check' | 'state_backup' | 'state_backup_upload', on: boolean) => withStepUp(() => runAction<{ task: string; on: boolean }>('housekeeping.set_task', { task, on }));
/** Shows every dismissed notice and the Getting started card again (plan 0020 D7). */
export const showDismissed = () => runAction<{ dismissed: number }>('attention.dismiss', { clear: true });
export const runNow = () => runAction<{ job_id: number }>('housekeeping.run_now', {});
export const checkUpdate = () => runAction<Schemas['SystemUpdateCheckOutput']>('system.update_check', {});
export const startUpdate = (version: string) => withStepUp(() => runAction<{ job_id: number }>('system.update', version ? { version } : {}));

/** The minimum the server enforces (plan 0010 D11); the page checks it first so the refusal is immediate. */
export const MIN_PASSPHRASE = 12;

/** The icon for an attention item: the word is always in the text, the icon is decoration. A notice is info; a warning is a warning. */
export const attentionIcon = (a: Attention): IconName => (a.severity === 'warning' ? 'warn' : 'info');
export const attentionLinkText = (a: Attention) =>
	a.link.endsWith('#updates') ? 'Open Updates' : a.link.endsWith('#ports') ? 'Open the app’s ports' : a.link.endsWith('#access') ? 'Open the database' : a.link === '/services' ? 'Open Services' : a.link === '/databases' ? 'Open Databases' : a.link === '/servers/local' ? 'Open this server' : 'Open Backups';

/** The size of an archive: "1.2 MiB", "512 KiB", "900 bytes". Never "0" for a size that is not known. */
export function sizeText(n: number | null | undefined): string {
	if (typeof n !== 'number' || n < 0) return 'Unknown size';
	if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(1)} GiB`;
	if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MiB`;
	if (n >= 1 << 10) return `${Math.round(n / (1 << 10))} KiB`;
	return `${n} bytes`;
}

/** What the newest update job says, in words (a job state is never shown raw). */
export function jobWords(j: Maintenance['update']['job']): { symbol?: string; icon?: IconName; word: string; busy: boolean } | undefined {
	if (!j) return undefined;
	switch (j.state) {
		case 'queued':
			return { symbol: '◌', word: 'Update queued', busy: true };
		case 'running':
			return { symbol: '◌', word: 'Updating: waiting for jobs, verifying and restarting', busy: true };
		case 'succeeded':
			return { symbol: '●', word: 'Update finished', busy: false };
		case 'deferred':
			return { icon: 'warn', word: 'Update deferred', busy: false };
		case 'failed':
			return { icon: 'error', word: 'Update failed', busy: false };
		default:
			return { symbol: '◌', word: 'Update state unknown', busy: false };
	}
}

/** The release page of a version on GitHub (the panel shows no notes of its own). */
export const releasePage = (base: string, version: string) => (/^https:\/\//.test(base) && /^\d+\.\d+\.\d+/.test(version) ? `${base}/tag/v${version}` : '');
