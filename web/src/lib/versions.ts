// Kept versions (plan 0019 D4-D6): the view model of a service's Kept versions card and its delete dialogs.
// Pure functions plus the two action calls. Every server string is shown as text; a size that Docker did not
// report is "◌ Unknown", never 0.
import { runAction } from './api';
import type { components } from './api-types';
import { sizeText } from './observe';
import type { IconName, Mark } from './mark';

type Schemas = components['schemas'];
export type Versions = Schemas['ServicesVersionsOutput'];
export type Version = Versions['versions'][number];
export type Removed = Schemas['ServicesRemoveVersionsOutput'];

export const getVersions = (ref: string, signal?: AbortSignal) => runAction<Versions>('services.versions', { service: ref }, signal);

/** The registry host of an image reference ("ghcr.io" in ghcr.io/acme/api:2.4), "docker.io" when none is written. */
export function registryHost(ref: string): string {
	const first = ref.split('/')[0];
	return ref.includes('/') && (first.includes('.') || first.includes(':') || first === 'localhost') ? first : 'docker.io';
}

/** What an app made without an image has until its first build. */
export const NO_BUILD = 'serverdock.invalid/pending:none';
/** Built on this server (git or an upload): its reference carries ServerDock's own placeholder host and no registry has it. */
export const builtHere = (ref: string | undefined) => !!ref && ref.startsWith('serverdock.invalid/');

/** "ghcr.io/acme/api:2.4", else the short id. */
export const versionRef = (v: Version) => v.refs[0] ?? `${v.image_id.replace(/^sha256:/, '').slice(0, 12)}`;

/** The number the version is named by: its newest deploy. */
export const versionNumber = (v: Version) => v.deploys[0];

export const STATE_WORDS: Record<string, Mark & { tone: 'normal' | 'strong' | 'dashed' }> = {
	live: { symbol: '●', word: 'Live', tone: 'normal' },
	in_use: { symbol: '…', word: 'In use', tone: 'normal' },
	kept: { symbol: '○', word: 'Kept', tone: 'dashed' },
	kept_elsewhere: { symbol: '○', word: 'Kept', tone: 'dashed' },
	over_limit: { icon: 'high', word: 'Removed at the next cleanup', tone: 'strong' },
	missing: { symbol: '◌', word: 'Missing', tone: 'dashed' },
	kept_for_going_back: { symbol: '○', word: 'Kept for going back', tone: 'dashed' }
};

/** The State badge's words ("Kept by shop/web" for a version another service keeps). */
export function stateWords(v: Version): Mark & { tone: 'normal' | 'strong' | 'dashed' } {
	const w = STATE_WORDS[v.state] ?? { symbol: '◌', word: 'Unknown', tone: 'dashed' as const };
	if (v.state === 'kept_elsewhere' && v.shared_with?.length) return { ...w, word: `Kept by ${v.shared_with.join(', ')}` };
	return w;
}

/** What deleting the version does to rollback (the server's if_deleted), in words that warn before the delete. */
export function ifDeletedText(v: Version): string {
	if (v.if_deleted === 'pull_again') return `Pulls again from ${registryHost(versionRef(v))}`;
	return builtHere(versionRef(v)) ? 'Not possible once deleted (built here)' : 'Not possible once deleted (no digest recorded)';
}

/** The sizes of the versions that "Delete all but live" would remove (an upper bound), or undefined when none is known. */
export const deletableVersions = (vs: Version[]) => vs.filter((v) => v.deletable && v.state !== 'live');
export function sumSizes(vs: Version[]): number | undefined {
	let any = false;
	let total = 0;
	for (const v of vs) {
		if (typeof v.size === 'number' && v.size >= 0) {
			any = true;
			total += v.size;
		}
	}
	return any ? total : undefined;
}
/** "up to 312 MiB", or "size unknown" for a version Docker did not list. */
export const upTo = (n: number | null | undefined) => (typeof n === 'number' && n >= 0 ? `up to ${sizeText(n)}` : 'size unknown');
/** The Size cell: never 0 for what is not known. */
export const sizeCell = (n: number | null | undefined) => (typeof n === 'number' && n >= 0 ? sizeText(n) : '◌ Unknown');

/** The busy reason the server gives while any deploy, restart or delete is queued or running. */
export const BUSY_FRAGMENT = 'queued or running';
export const isBusyReason = (why: string | undefined) => !!why && why.includes(BUSY_FRAGMENT);

/** The one-version dialog. */
export function deleteOneSpec(ref: string, v: Version, git: boolean) {
	const n = versionNumber(v);
	const lines = [`Image ${v.image_id.replace(/^sha256:/, '').slice(0, 12)}…, ${upTo(v.size)}.`];
	const warnings: string[] = [];
	// An app without a Git source was made with `serverdock up`: the folder is where its code is.
	const again = git ? ' To run this code again, build it again from git.' : ' To run this code again, run serverdock up again.';
	if (v.if_deleted === 'pull_again') lines.push(`Rolling back to #${n} will pull it again from ${registryHost(versionRef(v))} by digest. That fails if the registry no longer has it.`);
	else warnings.push(`#${n} ${builtHere(versionRef(v)) ? 'was built here' : 'has no recorded digest'}: it can no longer be rolled back to.${builtHere(versionRef(v)) ? again : ''}`);
	lines.push('Recorded in the audit log. Next, you confirm with a fresh two-factor code.');
	return { title: `Delete version #${n} of ${ref}?`, lines, warnings, confirm: `Delete version #${n}`, danger: true };
}

/** The sentence after a delete, from the server's summary (never said before the answer arrives). */
export const doneText = (out: Removed) => `Done: ${out.summary}`;
