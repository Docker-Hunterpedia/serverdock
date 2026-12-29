// The words of ShieldDock's security pages (plan 0059). "Unknown" is never "no problems".
import { runAction } from './api';
import type { components } from './api-types';

export type SecurityStatus = components['schemas']['SecurityStatusOutput'];
export type VulnState = SecurityStatus['vulnerabilities'];
export type VulnList = components['schemas']['SecurityVulnerabilitiesOutput'];
export type Finding = VulnList['items'][number];
export type Thing = SecurityStatus['end_of_support'][number];

export const securityStatus = (signal?: AbortSignal) => runAction<SecurityStatus>('security.status', {}, signal);
export const securityList = (limit: number, signal?: AbortSignal) => runAction<VulnList>('security.vulnerabilities', { limit }, signal);
export const securityCheck = () => runAction<{ queued: boolean }>('security.check', {});
export const securitySetDaily = (on: boolean) => runAction<{ queued: boolean }>('security.set_daily', { on });

export const priorityWord = (p: string | undefined) => (p ? p[0].toUpperCase() + p.slice(1) : 'Not rated');

export const FIX_WORDS: Record<string, string> = {
	update_waiting: 'A waiting update fixes it',
	restart: 'Needs a restart',
	pro: 'Fix needs Ubuntu Pro',
	not_waiting: 'A fix exists, but it is not among your waiting updates',
	no_fix: 'No fix yet',
	unknown: 'A fix exists; check for updates to see if it is waiting'
};

/** The number of problems, or a dash when it is not known. Never 0 for unknown. */
export const countText = (v: VulnState) => (v.state === 'ok' && v.counts ? String(v.counts.total) : '–');

/** One line about the vulnerability check, for the Overview. */
export function vulnLine(v: VulnState): string {
	if (v.state === 'off') return 'Not checked yet.';
	if (v.state !== 'ok' || !v.counts) return `Unknown. ${v.reason ?? ''}`.trim();
	const c = v.counts;
	if (c.total === 0) return `No known problems in ${v.packages} packages; ${v.not_checked_count ?? 0} not checked.`;
	const used = c.used === undefined ? 'used in attacks: unknown' : `${c.used} used in attacks`;
	return `${c.total} known problems: ${used}, ${c.critical + c.high} critical or high.`;
}

export const supportWord: Record<string, string> = { supported: 'Supported', ending: 'Ends soon', ended: 'Ended', unknown: 'Unknown' };

// App dependencies (plan 0061). Only the state "ok" may say "no known problems".
export type DepApps = components['schemas']['DependenciesStatusOutput'];
export type DepApp = DepApps['apps'][number];
export type DepFindings = components['schemas']['DependenciesFindingsOutput'];
export type DepFinding = DepFindings['items'][number];

export const depStatus = (signal?: AbortSignal) => runAction<DepApps>('dependencies.status', {}, signal);
export const depFindings = (service: string, signal?: AbortSignal) => runAction<DepFindings>('dependencies.findings', { service }, signal);
export const depSet = (service: string, on: boolean) => runAction<{ queued: boolean }>('dependencies.set', { service, on });
export const depCheck = (service: string) => runAction<{ queued: boolean }>('dependencies.check', { service });

export const DEP_WORDS: Record<DepApp['state'], string> = {
	unavailable: 'Cannot be checked',
	off: 'Not checked',
	waiting: 'Waiting for an administrator',
	checking: 'Being checked',
	unchecked: 'Not checked',
	outdated: 'Old results',
	unknown: 'Unknown',
	incomplete: 'Incomplete',
	ok: 'Checked'
};

/** What the table says in "Problems": never "none" unless the answer is complete and current. */
export function depProblems(a: DepApp): string {
	const c = a.counts;
	if (c && c.total > 0) return `${c.total}${c.harmful ? ` (${c.harmful} harmful)` : ''}`;
	if (a.state === 'ok') return `No known problems in ${a.packages ?? 0} packages; ${a.left_out} not checked`;
	return 'Unknown';
}

/** What "Copy for your AI" copies: names, versions, ids and fixed versions, and nothing else. */
export function depQuestion(items: DepFinding[]): string {
	const lines = items.slice(0, 50).map((f) => `- ${f.ecosystem} ${f.package} ${f.version}: ${f.cve || f.id}, ${f.fixed?.length ? `fixed in ${f.fixed.join(' or ')}` : 'no fixed version listed'}`);
	return ['These packages of my app have known security problems. How do I update them safely?', ...lines].join('\n');
}
