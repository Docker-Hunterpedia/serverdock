// Servers (plan 0031 D12): the words for a server's status, the texts the Servers page, the service pages and the Overview
// share. Every string from a remote agent (attention, versions, Docker) is rendered as text by the pages, never as markup.
import { runAction } from './api';
import type { components } from './api-types';
import type { Mark } from './mark';
import { daysUntil } from './time';

type Schemas = components['schemas'];
export type ServerRow = Schemas['ServersListOutput']['servers'][number];
export type ServerDetail = Schemas['ServersGetOutput'];
export type SyncResult = Schemas['ServersSyncOutput'];

export const GUIDE_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/add-a-server.md';

export const listServers = (signal?: AbortSignal) => runAction<{ servers: ServerRow[]; enabled: boolean }>('servers.list', {}, signal);
export const getServer = (name: string, signal?: AbortSignal) => runAction<ServerDetail>('servers.get', { name }, signal);
export const serverPath = (name: string) => `/servers/${encodeURIComponent(name)}`;

const STATUS: Record<string, Mark> = {
	connected: { icon: 'ok', word: 'Connected' },
	syncing: { symbol: '…', word: 'Checking' },
	sync_failed: { icon: 'warn', word: 'Check failed' },
	offline: { icon: 'warn', word: 'Offline' },
	pending: { symbol: '○', word: 'Waiting to enroll' },
	revoked: { symbol: '◌', word: 'Revoked' },
	too_old: { icon: 'warn', word: 'Agent too old' },
	instance_changed: { icon: 'error', word: 'Docker identity changed' },
	upgrading: { symbol: '…', word: 'Upgrading agent' }
};
/** The icon and word of a status (never colour alone). A word this build does not know is shown as unknown. */
export function statusMark(status: string, tokenExpired = false): Mark {
	if (status === 'pending' && tokenExpired) return { symbol: '◌', word: 'Token expired' };
	return STATUS[status] ?? { symbol: '◌', word: 'Unknown' };
}

/** Whether a server's status needs the user (the Overview lists these). Every status that hides its services' own entries is here. */
export const needsAttention = (r: Pick<ServerRow, 'status' | 'attention' | 'kind'>): boolean =>
	r.kind !== 'local' && (['offline', 'too_old', 'instance_changed', 'revoked', 'syncing', 'sync_failed'].includes(r.status) || (r.status === 'connected' && !!r.attention));

/** What is wrong and what to do about it, one line per reason. The agent's own reason text is added when it sent one. */
export function reasonLines(name: string, r: Pick<ServerRow, 'status' | 'attention' | 'last_seen_at' | 'upgrading_until'>): string[] {
	const out: string[] = [];
	switch (r.status) {
		case 'offline':
			out.push(`${name} is not connected${r.last_seen_at ? `: last seen ${absoluteText(r.last_seen_at)}` : ' and has not been seen yet'}. Its apps keep running, but nothing can be deployed or changed on it until it connects. Check that serverdock agent is running there and can reach this server, then use Check now.`);
			break;
		case 'too_old':
			out.push(`The agent on ${name} is older than this server and can only send logs. Upgrade serverdock there, restart the agent, then use Check now.`);
			break;
		case 'instance_changed':
			out.push(`${name}'s Docker identity changed. Nothing is deployed or changed on it. If you did not reinstall or move it, revoke it; otherwise re-enroll it.`);
			break;
		case 'syncing':
			out.push(`ServerDock is checking ${name} now. Deploys wait for it to finish. Use Check now to see the result.`);
			break;
		case 'sync_failed':
			out.push(`The last check of ${name} did not finish, so its state is not known. Deploys and changes are refused until a check finishes. Use Check now to try again.`);
			break;
		case 'upgrading':
			out.push(`The agent on ${name} is upgrading itself and is unreachable for a short while. Its apps keep running. Deploys and changes wait until it is back and checked${r.upgrading_until ? `, or until ${absoluteText(r.upgrading_until)}` : ''}. Use Refresh on this page to see how it went.`);
			break;
		case 'revoked':
			out.push(`${name} was revoked: its certificate is refused. Its apps keep running there unmanaged. To manage it again, add it again with a new token.`);
			break;
		default:
			break;
	}
	if (r.attention && (r.status === 'connected' || r.status === 'instance_changed' || r.status === 'too_old' || r.status === 'offline' || r.status === 'sync_failed')) out.push(`Reported: ${r.attention}`);
	return out;
}

/** The honest result of Check now: only "synced" says everything is fine. */
export function syncText(name: string, r: SyncResult): string {
	if (r.synced) return `Checked ${name}: connected, its routes are applied and nothing needs attention.`;
	if (r.reason) return `Checked ${name}, but it needs attention: ${r.reason}${r.applied ? ' Its routes were applied.' : ' Its routes were not applied.'}`;
	return `Checked ${name}, but not everything is done: ${r.applied ? 'its routes were applied' : 'its routes were not applied'}. See Needs attention.`;
}

/** Why a deploy is refused on a server in this status (the banner and the disabled buttons). Empty: not refused. */
export function refusalText(server: string, status: string | undefined): string {
	switch (status) {
		case undefined:
		case '':
		case 'connected':
		case 'local':
			return '';
		case 'syncing':
			return `${server} is being checked. Deploys and changes wait until the check ends: try again in a moment.`;
		case 'sync_failed':
			return `The last check of ${server} did not finish. Deploys and changes are refused until a check finishes: use Check now on its page.`;
		case 'offline':
			return `${server} is offline. Deploys and changes are refused until it connects.`;
		case 'upgrading':
			return `The agent on ${server} is upgrading. Deploys and changes wait until it is back and checked: try again in a few minutes.`;
		case 'revoked':
			return `${server} was revoked. Its apps keep running there unmanaged; nothing can be deployed or changed.`;
		case 'pending':
			return `${server} has not finished enrolling.`;
		case 'too_old':
			return `The agent on ${server} is too old to deploy. Upgrade it first.`;
		case 'instance_changed':
			return `${server}'s Docker identity changed. Nothing can be deployed or changed until you revoke or re-enroll it.`;
		default:
			return `${server} is not ready (${status}). Deploys and changes are refused.`;
	}
}

export const METRICS_TEXT = 'Not available for servers other than this one yet.';

/** Bytes as a short size ("12.4 GB"). */
export function size(n: number): string {
	const u = ['B', 'KB', 'MB', 'GB', 'TB'];
	let v = n;
	let i = 0;
	while (v >= 1000 && i < u.length - 1) {
		v /= 1000;
		i++;
	}
	return `${i === 0 ? v : v.toFixed(1)} ${u[i]}`;
}

function absoluteText(iso: string): string {
	const d = new Date(iso);
	return Number.isNaN(d.getTime()) ? 'unknown' : d.toISOString().slice(0, 16).replace('T', ' ') + ' UTC';
}

/** Days until a certificate expires; flagged at 30 days or less. */
export const CERT_WARN_DAYS = 30;

/** Whole days left on a server's certificate, from the hub's count or the date; null when it has none. The one count the list and the detail share. */
export const certDaysLeft = (s: { cert_not_after?: string; cert_days_left?: number | null }): number | null => s.cert_days_left ?? (s.cert_not_after ? daysUntil(s.cert_not_after) : null);

/** "Expires today", "Expires in 1 day", "Expires in N days" (a negative count is "Expired"). */
export const expiresText = (days: number): string => (days < 0 ? 'Expired' : days === 0 ? 'Expires today' : days === 1 ? 'Expires in 1 day' : `Expires in ${days} days`);

/** A reason from the hub without its closing full stop, so the sentence around it can end its own. */
const reasonText = (r: string | undefined, none: string): string => (r?.trim() ? r.trim().replace(/\.+$/, '') : none);

/** What the certificate line says besides its date: renewal state in words, never a promise (plan 0033 D6). */
export function certNote(s: { cert_not_after?: string; cert_days_left?: number | null; connected?: boolean; renewal?: { state: string; reason?: string; until?: string } | null }): { text: string; warn: boolean } | null {
	const days = certDaysLeft(s);
	if (days === null) return null;
	if (days < 0) return { text: 'Expired: it can no longer connect. Re-enroll it with a new token.', warn: true };
	const r = s.renewal;
	if (r?.state === 'pending') return { text: 'A new certificate was issued and is installed when the server reconnects.', warn: false };
	if (r?.state === 'paused') return { text: `Renewal is paused${r.until ? ` until ${absoluteText(r.until)}` : ''}: ${reasonText(r.reason, 'the reason is unknown')}.`, warn: true };
	if (r?.state === 'failed') return { text: `The last renewal failed: ${reasonText(r.reason, 'no reason was given')}. It is tried again at the next daily check.`, warn: true };
	if (r?.state === 'skipped') return { text: `Not renewed today: ${reasonText(r.reason, 'the reason is unknown')}. It is tried again.`, warn: days <= CERT_WARN_DAYS };
	if (days <= CERT_WARN_DAYS) return { text: s.connected ? 'It renews at the next daily check.' : 'It renews when the server is connected. If it expires first, re-enroll it.', warn: true };
	return null;
}

/** The SSH install command (run on a Linux machine that has serverdock): the token goes through a 0600 file, never the command line. */
export function sshCommand(a: { token: string; server_url: string; ca_fingerprint: string }, edge: boolean, view = false): string {
	return `umask 077\nT=$(mktemp) && cat > "$T" <<'EOF'\n${a.token}\nEOF\nserverdock servers install --ssh USER@HOST --host-key SHA256:... --server '${a.server_url || 'wss://HUB_ADDRESS:7443/agent/connect'}' --ca-fingerprint '${a.ca_fingerprint}' --enroll-token-file "$T"${edge ? ' --proxy' : ''}${view ? ' --docker-page=view' : ''}\nrm -f "$T"\n`;
}

/** Worker or edge, from what the agent says it can do. */
export const agentShape = (caps?: string[]): string => (caps?.includes('proxy/1') ? 'Edge server: serves its own domains' : 'Worker: runs apps, no domains');

/** Whether Upgrade agent is offered: connected, can upgrade itself and is not at the hub's version. */
export const canUpgrade = (s: Pick<ServerDetail, 'kind' | 'status' | 'caps' | 'agent_version' | 'hub_version'>): boolean =>
	s.kind !== 'local' && s.status === 'connected' && !!s.caps?.includes('upgrade/1') && !!s.agent_version && !!s.hub_version && s.agent_version !== s.hub_version;

/** The agent's report of its last upgrade, in words. The phase decides the wording; the reason is the agent's own text. */
export function lastUpgradeText(u: NonNullable<ServerDetail['last_upgrade']>): string {
	const w: Record<string, string> = {
		done: 'done',
		trial: 'trying the new version: it goes back to the old one if it cannot reach this server',
		rolled_back: 'put back to the old version',
		hub_timeout: 'did not reach this server in time, so the old version was put back',
		kept_below_floor_risk: 'kept, but it has not reached this server since'
	};
	return `${u.from} to ${u.to}: ${w[u.phase] ?? u.phase}${u.reason ? ` (${u.reason})` : ''}${u.at ? `, ${u.at.slice(0, 16).replace('T', ' ')} UTC` : ''}`;
}
