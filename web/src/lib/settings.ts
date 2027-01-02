// The Settings home (plan 0027): the groups and cards, the status line of each card from settings.summary, the
// "Needs action" strip and the redirects of the old URLs. A leaf file with no runtime imports, so a plain node test can
// load it. Every figure comes from the server as a count or a date; the words are made here.
import type { IconName } from './mark';
import type { NavIcon } from './Icon.svelte';

export type Tone = 'ok' | 'info' | 'warn' | 'error';
export type Status = { icon: IconName; text: string; tone: Tone };

type Sec = { unavailable?: boolean };
export type Summary = {
	security: Sec & { totp_on: boolean; passkeys: number; recovery_codes_left: number };
	sessions: Sec & { count: number; others: number };
	tokens: Sec & { active: number; expiring_soon: number; soonest_days?: number };
	panel: Sec & { domain?: string; trusted: boolean };
	https: Sec & { domains: number; needs_action: number };
	certificates: Sec & { count: number; expiring: number; expired: number; unused: number; soonest_days?: number };
	notifications: Sec & { channels: number; failing: number; last_sent_at?: string };
	registries: Sec & { count: number };
	builds: Sec & { github_app: boolean; git_tokens: number };
	backups: Sec & { passphrase_set: boolean; daily_on: boolean; last_at?: string; last_outcome?: string; stale: boolean; offsite?: string };
	updates: Sec & { running: string; newest?: string; newer: boolean; last_outcome?: string };
	housekeeping: Sec & { last_at?: string; last_outcome?: string; disk_pct?: number };
};
export type SectionKey = keyof Summary;

// 'servers', 'dns', 'people' and 'devices' have no field in settings.summary: their status lines are fixed text and the pages
// read their own data (plans 0029, 0039 and 0047).
export type CardKey = SectionKey | 'servers' | 'people' | 'dns' | 'devices';
export type CardDef = { key: CardKey; title: string; href: string; blurb: string; icon: NavIcon };
export type GroupDef = { id: string; title: string; short: string; icon: NavIcon; cards: CardDef[] };

export const GROUPS: GroupDef[] = [
	{
		id: 'account',
		title: 'Account and security',
		short: 'Account',
		icon: 'lockshield',
		cards: [
			{ key: 'security', title: 'Security', href: '/settings/security', icon: 'lockshield', blurb: "Password, two-factor, passkeys and this server's certificate." },
			{ key: 'sessions', title: 'Sessions', href: '/settings/security/sessions', icon: 'monitor', blurb: 'Where you are signed in. Sign out other devices.' },
			{ key: 'devices', title: 'Devices', href: '/settings/devices', icon: 'phone', blurb: 'Get alerts on your phone or in a browser.' },
			{ key: 'tokens', title: 'API tokens', href: '/settings/security/tokens', icon: 'key', blurb: 'Let a script or an AI client call ServerDock.' },
			{ key: 'people', title: 'People', href: '/settings/people', icon: 'people', blurb: 'Invite members, change roles, sign people out and remove them.' }
		]
	},
	{
		id: 'server',
		title: 'Server and network',
		short: 'Server',
		icon: 'servers',
		cards: [
			{ key: 'panel', title: 'Panel address', href: '/settings/panel', icon: 'globe', blurb: 'The domain of this panel, and whether the IP address still works.' },
			{ key: 'dns', title: 'DNS', href: '/settings/dns', icon: 'globe', blurb: 'Cloudflare zones, so ServerDock can create the DNS records of your domains.' },
			{ key: 'https', title: 'HTTPS', href: '/settings/https', icon: 'lock', blurb: 'Certificates for your domains, the contact email and the authority.' },
			{ key: 'certificates', title: 'Certificates', href: '/settings/certificates', icon: 'cert', blurb: 'Your own certificates, such as Cloudflare Origin CA, for domains to use.' },
			{ key: 'servers', title: 'Servers', href: '/servers', icon: 'servers', blurb: 'Connect more servers to this panel.' },
			{ key: 'notifications', title: 'Notifications', href: '/settings/notifications', icon: 'bell', blurb: 'Where failed deploys and alerts are sent.' }
		]
	},
	{
		id: 'apps',
		title: 'Apps and builds',
		short: 'Apps and builds',
		icon: 'pkg',
		cards: [
			{ key: 'registries', title: 'Registries', href: '/settings/registries', icon: 'pkg', blurb: 'Sign-ins for private image registries.' },
			{ key: 'builds', title: 'Builds', href: '/settings/builds', icon: 'wrench', blurb: 'Build limits, the GitHub App and git tokens.' }
		]
	},
	{
		id: 'backups',
		title: 'Backups and maintenance',
		short: 'Maintenance',
		icon: 'wrench',
		cards: [
			{ key: 'backups', title: 'Backups', href: '/settings/backups', icon: 'archive', blurb: "Backup targets, the panel's own backups and the passphrase." },
			{ key: 'updates', title: 'Updates', href: '/settings/updates', icon: 'refresh', blurb: 'The version running, the daily check and the last update.' },
			{ key: 'housekeeping', title: 'Housekeeping', href: '/settings/housekeeping', icon: 'disk', blurb: 'Disk use, cleanup of old images and the daily run.' }
		]
	}
];

const plural = (n: number, one: string, many = one + 's') => `${n} ${n === 1 ? one : many}`;
const clock = (iso?: string) => (iso && !Number.isNaN(Date.parse(iso)) ? new Date(iso).toISOString().slice(11, 16) : '');
const inDays = (d?: number) => (d === 1 ? 'in 1 day' : `in ${d ?? 0} days`);
const ok = (text: string): Status => ({ icon: 'ok', text, tone: 'ok' });
const info = (text: string): Status => ({ icon: 'info', text, tone: 'info' });
const warn = (text: string): Status => ({ icon: 'warn', text, tone: 'warn' });
const bad = (text: string): Status => ({ icon: 'error', text, tone: 'error' });

/** The status line of one card. A section the server could not read says so, in words, with the info icon. */
export function statusOf(key: CardKey, s: Summary | undefined): Status {
	if (key === 'servers') return info('Other servers that report to this one');
	if (key === 'people') return info('Who can sign in here');
	if (key === 'dns') return info('Zones, tokens and this server’s address');
	if (key === 'devices') return info('Your own phones and browsers');
	const sec = s?.[key] as Sec | undefined;
	if (!s || !sec || sec.unavailable) return info('Status unavailable');
	switch (key) {
		case 'security': {
			const v = s.security;
			const bits = [v.totp_on ? 'Two-factor on' : 'Two-factor off', plural(v.passkeys, 'passkey'), plural(v.recovery_codes_left, 'recovery code')];
			return v.totp_on ? ok(bits.join(' · ')) : warn(bits.join(' · '));
		}
		case 'sessions': {
			const v = s.sessions;
			return info(`${plural(v.count, 'session')} · ${v.others === 0 ? 'only this device' : `${plural(v.others, 'other')}`}`);
		}
		case 'tokens': {
			const v = s.tokens;
			if (v.active === 0) return info('No active tokens');
			const t = `${v.active} active`;
			return v.expiring_soon > 0 ? warn(`${t} · ${v.expiring_soon} expires ${inDays(v.soonest_days)}`) : info(t);
		}
		case 'panel': {
			const v = s.panel;
			if (!v.domain) return info('No domain yet · self-signed certificate');
			return v.trusted ? ok(`${v.domain} · trusted certificate`) : warn(`${v.domain} · certificate not trusted yet`);
		}
		case 'https': {
			const v = s.https;
			if (v.domains === 0) return info('No domains yet');
			return v.needs_action > 0 ? warn(`${plural(v.domains, 'domain')} · ${v.needs_action} needs action`) : ok(plural(v.domains, 'domain'));
		}
		case 'certificates': {
			const v = s.certificates;
			if (v.count === 0) return info('None stored');
			if (v.expired > 0) return bad(`${v.expired} expired · ${v.count} stored`);
			if (v.expiring > 0) return warn(`${v.count} stored · ${v.expiring} expires ${inDays(v.soonest_days)}`);
			return ok(`${v.count} stored`);
		}
		case 'notifications': {
			const v = s.notifications;
			if (v.channels === 0) return info('No channels yet');
			if (v.failing > 0) return bad(`Last send failed on ${plural(v.failing, 'channel')}`);
			const t = clock(v.last_sent_at);
			return ok(`${plural(v.channels, 'channel')}${t ? ` · last sent ${t} UTC` : ''}`);
		}
		case 'registries': {
			const v = s.registries;
			return info(v.count === 0 ? 'No registries yet' : plural(v.count, 'registry', 'registries'));
		}
		case 'builds': {
			const v = s.builds;
			const t = `${v.github_app ? 'GitHub App connected' : 'GitHub App not connected'} · ${plural(v.git_tokens, 'git token')}`;
			return v.github_app ? ok(t) : info(t);
		}
		case 'backups': {
			const v = s.backups;
			if (!v.passphrase_set) return warn("No passphrase: the panel isn't backed up");
			if (v.last_outcome === 'failed') return bad(`Last panel backup failed${clock(v.last_at) ? ` at ${clock(v.last_at)} UTC` : ''}`);
			if (v.stale || !v.daily_on) return warn(v.daily_on ? 'Last panel backup is old' : 'Daily panel backup is off');
			return ok(v.last_at ? `Last panel backup ${clock(v.last_at)} UTC · ${v.last_outcome === 'ok' ? 'OK' : (v.last_outcome ?? 'OK')}` : 'Daily panel backup on');
		}
		case 'updates': {
			const v = s.updates;
			if (v.last_outcome === 'rolled_back') return warn(`${v.running} · the last update was rolled back`);
			return v.newer ? info(`${v.running} · ${v.newest} available`) : ok(`${v.running} · up to date`);
		}
		case 'housekeeping': {
			const v = s.housekeeping;
			const disk = v.disk_pct !== undefined ? `Disk ${v.disk_pct}% used` : '';
			const run = v.last_outcome ? `daily run ${clock(v.last_at)} UTC ${v.last_outcome === 'ok' ? 'OK' : v.last_outcome}` : 'no daily run yet';
			const t = [disk, run].filter(Boolean).join(' · ');
			if (v.last_outcome === 'failed' || (v.disk_pct ?? 0) >= 90) return warn(t);
			return ok(t);
		}
	}
}

const RANK: Record<Tone, number> = { error: 3, warn: 2, info: 1, ok: 0 };

/** The worst warning or error across the cards, in the order of the groups; nothing when every card is fine. */
export function worst(s: Summary | undefined): { card: CardDef; status: Status } | undefined {
	let best: { card: CardDef; status: Status; rank: number } | undefined;
	for (const g of GROUPS)
		for (const card of g.cards) {
			const status = statusOf(card.key, s);
			const rank = RANK[status.tone];
			if (rank >= 2 && (!best || rank > best.rank)) best = { card, status, rank };
		}
	return best && { card: best.card, status: best.status };
}

// ---- the old URLs ---------------------------------------------------------------------------------------------

const SECURITY_HASHES: Record<string, string> = {
	'#sessions-heading': '/settings/security/sessions',
	'#tokens-heading': '/settings/security/tokens',
	'#passkeys-heading': '/settings/security/passkeys',
	'#panel-heading': '/settings/security/server',
	'#password-heading': '/settings/security/sign-in#password-heading',
	'#totp-heading': '/settings/security/sign-in#totp-heading',
	'#codes-heading': '/settings/security/sign-in#codes-heading'
};

/** Where an old Settings URL now lives, or undefined when the URL is already right. Pure: path and hash in, path out. */
export function redirectFor(pathname: string, hash: string): string | undefined {
	const p = pathname.replace(/\/+$/, '');
	if (p === '/settings/security') return SECURITY_HASHES[hash];
	if (p === '/settings/backups') return hash === '#target' ? '/settings/backups/storage' : undefined;
	if (p === '/settings/maintenance') return hash === '#updates' ? '/settings/updates' : '/settings/backups';
	return undefined;
}

/** An internal link written for an old URL (the server still sends "/settings/maintenance#updates"), as the new URL. */
export function currentHref(link: string): string {
	const i = link.indexOf('#');
	const path = i < 0 ? link : link.slice(0, i);
	return redirectFor(path, i < 0 ? '' : link.slice(i)) ?? link;
}
