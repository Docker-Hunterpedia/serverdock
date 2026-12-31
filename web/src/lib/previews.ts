// Plan 0045 F1, F2: the previews of pull requests (previews.*): types and words.
import type { components } from './api-types';
import { absolute, relative } from './time';
import type { IconName } from './mark';

type Schemas = components['schemas'];

export type Preview = NonNullable<Schemas['PreviewsListOutput']['previews']>[number];
export type PreviewSettings = Schemas['PreviewsSettingsGetOutput'];
export type PreviewSettingsInput = Schemas['PreviewsSettingsSetInput'];
export type PreviewSettingsSaved = Schemas['PreviewsSettingsSetOutput'];
export type PreviewVariable = NonNullable<PreviewSettingsInput['variables']>[number];
export type HookReset = Schemas['PreviewsHookResetOutput'];

const STATES: Record<string, { symbol?: string; word: string; icon?: IconName }> = {
	waiting: { symbol: '◌', word: 'Waiting for approval' },
	limit: { word: 'Not started: limit reached', icon: 'warn' },
	creating: { symbol: '◌', word: 'Being made' },
	active: { symbol: '●', word: 'Ready' },
	failed: { symbol: '✕', word: 'Failed', icon: 'error' },
	removing: { symbol: '◌', word: 'Being removed' },
	closed: { symbol: '○', word: 'Closed' }
};
export const previewState = (state: string) => STATES[state] ?? { symbol: '◌', word: 'Unknown' };

const ENDED: Record<string, string> = {
	closed: 'The pull request was closed.',
	age: 'It ended by its age.',
	removed: 'A person removed it.',
	base_gone: 'The project, or its preview settings, are gone.',
	restored: 'Removed because a ServerDock backup was restored.',
	reopened: 'It was opened again and starts when the removal is done.'
};

const short = (sha: string) => sha.slice(0, 7);

/** What has to be said beside the state: why, and which commit runs when another one waits. */
export function previewNotes(p: Preview, on = true): string[] {
	const out: string[] = [];
	if (p.needs_approval && p.applied_commit && p.applied_commit !== p.commit) out.push(`Running ${short(p.applied_commit)}. ${short(p.commit)} waits for approval.`);
	else if (p.needs_approval && p.state !== 'waiting') out.push(`${short(p.commit)} waits for approval.`);
	if ((p.state === 'removing' || p.state === 'closed') && p.reason_code) out.push(ENDED[p.reason_code] ?? '');
	if (p.state === 'limit' && on) out.push('It starts with the next push or with Rebuild.');
	if (p.state === 'removing') out.push('It stays listed until everything is deleted. A server that is offline has to come back first.');
	return out.filter(Boolean);
}

export const isOpen = (p: Preview) => p.state !== 'closed';

/** Rebuild makes a preview again, also one that ended by its age or by hand; not one closed at the git host, and a waiting one needs approval. */
export const canRebuild = (p: Preview) =>
	p.state === 'closed' || p.state === 'removing' ? p.reason_code === 'age' || p.reason_code === 'removed' || p.reason_code === 'restored' : p.state !== 'waiting';

export const ageFacts = (p: Preview, now: number): string[] =>
	p.state === 'closed' ? [p.closed_at ? `Closed ${absolute(p.closed_at)}` : 'Closed'] : [`Made ${relative(p.created_at, now)}`, `Ends ${absolute(p.expires_at)}`];

/** The repository's web address (GitHub's may be saved as owner/name). */
export function repositoryURL(s: Pick<PreviewSettings, 'provider' | 'repository'> | undefined): string {
	const r = s?.repository ?? '';
	if (!r) return '';
	const url = r.startsWith('https://') ? r : s?.provider === 'github' ? `https://github.com/${r}` : '';
	return url.replace(/\.git$/, '').replace(/\/+$/, '');
}

/** The pull request's page; empty when the repository is not known. */
export function pullLink(s: Pick<PreviewSettings, 'provider' | 'repository'> | undefined, number: number): string {
	const repo = repositoryURL(s);
	return repo && repo + (s?.provider === 'gitlab' ? `/-/merge_requests/${number}` : s?.provider === 'gitea' ? `/pulls/${number}` : `/pull/${number}`);
}

/** The page of one commit: what is approved, not what the pull request holds by now. */
export function commitLink(s: Pick<PreviewSettings, 'provider' | 'repository'> | undefined, sha: string): string {
	const repo = repositoryURL(s);
	return repo && repo + (s?.provider === 'gitlab' ? '/-/commit/' : '/commit/') + encodeURIComponent(sha);
}

/** "pr-12" of a preview's project; 0 for another environment. */
export function previewNumber(environment: string | undefined): number {
	const m = /^pr-([1-9][0-9]*)$/.exec(environment ?? '');
	return m ? Number(m[1]) : 0;
}
export const previewsPath = (project: string) => `/projects/${encodeURIComponent(project)}/previews`;
