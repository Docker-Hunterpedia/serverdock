// Plan 0011 (M8): types and words for notifications, alerts, housekeeping, logs and "update available".
import type { components } from './api-types';
import type { IconName, Mark } from './mark';

type Schemas = components['schemas'];

export type Channel = Schemas['NotifyListOutput']['channels'][number];
export type ChannelSet = Schemas['NotifySetInput'];
export type TestResult = Schemas['NotifyTestOutput'];
export type AlertRow = Schemas['AlertsRecentOutput']['alerts'][number];
export type Cleanup = Schemas['CleanupPreviewOutput'];
export type CleanupImage = Cleanup['images'][number];
export type Housekeeping = Schemas['HousekeepingStatusOutput'];
export type Update = Schemas['UpdatesListOutput']['services'][number];
export type SearchResult = Schemas['LogsSearchOutput'];

export const KIND_WORDS: Record<string, string> = { webhook: 'Webhook', telegram: 'Telegram', email: 'E-mail', discord: 'Discord', slack: 'Slack', ntfy: 'ntfy', gotify: 'Gotify', pushover: 'Pushover' };

export const ALERT_WORDS: Record<string, string> = {
	deploy_failed: 'Deploy failed',
	service_unhealthy: 'Service stopped',
	high_memory: 'High memory',
	high_cpu: 'High CPU',
	disk_low: 'Disk space low',
	cert_expiring: 'Certificate expiring',
	internal_ca_ending: 'Internal CA ending',
	internal_ca_confirm: 'Server to confirm for the internal CA',
	cleanup_failed: 'Cleanup failed',
	update_available: 'Update available',
	auto_update: 'Auto-update',
	auto_update_policy: 'Auto-update changed',
	shield: 'ShieldDock',
	host_restart: 'Restart check',
	host_update: 'Server update',
	task_failed: 'Command failed',
	restore_test_failed: 'Restore test failed',
	person_joined: 'Person joined',
	admin_added: 'Administrator added',
	login_reset: 'Login reset',
	networks_not_applied: 'Networks not applied',
	port_refusals: 'Port refusing connections',
	port_unconfirmed: 'Port change not confirmed',
	port_opened_by_token: 'Port opened by a token',
	database_access_closed: 'Database access closed',
	ci_deploy: 'Deploy from a CI job'
};

/** Where a channel sends, in words (never a secret: the webhook's URL is not known to the panel, only its host). */
export function channelTarget(c: Channel): string {
	const s = c.settings;
	switch (c.kind) {
		case 'webhook':
			return s.host ? `POST to ${s.host}` : 'Webhook';
		case 'telegram':
			return s.chat_id ? `Chat ${s.chat_id}` : 'Telegram';
		case 'email':
			return `${(s.to ?? []).join(', ')} via ${s.smtp_host ?? '?'}:${s.smtp_port ?? '?'}`;
	}
	return s.server ?? s.host ?? KIND_WORDS[c.kind] ?? c.kind;
}

/** A size in words; undefined or a negative number is unknown, never 0. */
export function sizeText(b: number | null | undefined): string {
	if (b === null || b === undefined || b < 0) return 'unknown';
	if (b >= 1 << 30) return `${(b / (1 << 30)).toFixed(1)} GiB`;
	if (b >= 1 << 20) return `${Math.round(b / (1 << 20))} MiB`;
	if (b >= 1 << 10) return `${Math.round(b / (1 << 10))} KiB`;
	return `${b} bytes`;
}

export const shortImage = (id: string) => id.replace(/^sha256:/, '').slice(0, 12);

export const UPDATE_WORDS: Record<string, Mark> = {
	up_to_date: { symbol: '●', word: 'Up to date' },
	available: { icon: 'info', word: 'Update available' },
	pinned: { symbol: '◆', word: 'Pinned to a digest' },
	unknown: { symbol: '◌', word: 'Unknown' }
};

/** The live log WebSocket's URL for a service. */
export function liveLogsURL(project: string, name: string, tail = 200, instance = ''): string {
	const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
	return `${proto}//${location.host}/api/v1/services/${encodeURIComponent(project)}/${encodeURIComponent(name)}/logs/live?tail=${tail}${instance ? `&instance=${encodeURIComponent(instance)}` : ''}`;
}
