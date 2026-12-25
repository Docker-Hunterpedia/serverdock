// Git builds in the SPA (plan 0007): the types of the builds.*, webhooks.*, git_tokens.*, github.* and
// services.set_git_source actions (from the generated API types), the words for a build's state and
// the small helpers the Builds tab and Settings > Builds share.
import { runAction } from './api';
import type { components } from './api-types';
import { deployStatusInfo } from './services';

type Schemas = components['schemas'];
export type BuildItem = Schemas['BuildsListOutput']['builds'][number] & { source?: string };
export type BuildGet = Schemas['BuildsGetOutput'] & { build: BuildItem };
export type BuildLog = Schemas['BuildsLogOutput'];
export type BuildSettings = Schemas['BuildsSettingsGetOutput']['settings'];
export type GitToken = Schemas['GitTokensListOutput']['tokens'][number];
export type GitTokenSetInput = Schemas['GitTokensSetInput'];
export type GithubStatus = Schemas['GithubStatusOutput'];
export type WebhookInfo = Schemas['WebhooksGetOutput'];
export type WebhookCreated = Schemas['WebhooksCreateOutput'];
export type GitSourceInput = Schemas['ServicesSetGitSourceInput']['git'];
export type StartedBuild = Schemas['BuildsStartOutput'];

export const BUILDS_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/decisions/0021-builds.md';

export const listBuilds = (ref: string, signal?: AbortSignal) => runAction<{ builds: BuildItem[] }>('builds.list', { service: ref }, signal).then((r) => r.builds);
export const getBuild = (ref: string, number: number, signal?: AbortSignal) => runAction<BuildGet>('builds.get', { service: ref, number }, signal);
export const getBuildLog = (ref: string, number: number, after: number, signal?: AbortSignal) => runAction<BuildLog>('builds.log', { service: ref, number, after }, signal);
export const listGitTokens = (signal?: AbortSignal) => runAction<{ tokens: GitToken[] }>('git_tokens.list', {}, signal).then((r) => r.tokens);
export const getGithubStatus = (signal?: AbortSignal) => runAction<GithubStatus>('github.status', {}, signal);

/** A build's state as word plus symbol (never colour alone); a status this panel does not know reads "Unknown". */
export const buildState = (status: string) => deployStatusInfo(status);
export const buildUnfinished = (status: string) => status === 'queued' || status === 'running';

const TRIGGERS: Record<string, string> = { user: 'Started by you', webhook: 'Webhook', github: 'GitHub push' };
export const triggerWord = (t: string) => (Object.hasOwn(TRIGGERS, t) ? TRIGGERS[t] : 'Unknown');
const STAGES: Record<string, string> = { builder: 'starting the builder', precheck: 'checking the git host', config: 'reading serverdock.toml', build: 'building', load: 'loading the image', deploy: 'queuing the deploy' };
export const stageWord = (s: string | undefined) => (s && Object.hasOwn(STAGES, s) ? STAGES[s] : undefined);
/** The short commit id; a build that never got to fetch one has none, which is said, not shown as empty. */
export const shortCommit = (c: string | undefined) => (c ? c.slice(0, 7) : undefined);

/** The commit's page on GitHub when the repository is on github.com, else undefined. */
export function commitURL(repoURL: string | undefined, commit: string | undefined): string | undefined {
	if (!repoURL || !commit || !/^[0-9a-f]{40}$/.test(commit)) return undefined;
	const m = /^https:\/\/github\.com\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+?)(?:\.git)?\/?$/.exec(repoURL);
	return m ? `https://github.com/${m[1]}/${m[2]}/commit/${commit}` : undefined;
}

/** The cpu setting in whole CPUs, "1" or "0.25". */
export const cpusText = (milli: number) => String(milli / 1000);
/** The CPU field's text in thousandths: undefined when it is not a number between 0.25 and 16 with at most 3 decimals. */
export function cpusMilli(text: string): number | undefined {
	const t = text.trim().replace(',', '.');
	if (!/^\d{1,2}(\.\d{1,3})?$/.test(t)) return undefined;
	const m = Math.round(Number(t) * 1000);
	return m >= 250 && m <= 16000 ? m : undefined;
}

/** The webhook's full URL on the address the panel was opened on (the server knows only the path). */
export const webhookUrl = (path: string) => `${location.origin}${path}`;
