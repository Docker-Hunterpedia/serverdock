// Cloudflare DNS (plan 0041): the types of the dns.* actions and the words the pages use for them.
import { Cancelled, ApiError, runAction } from './api';
import { serverPath } from './servers';
import type { components } from './api-types';

export type Schemas = components['schemas'];
export type Zones = Schemas['DnsZonesListOutput'];
export type Zone = Zones['zones'][number];
export type DnsRecord = Zones['pending_deletions'][number];
export type RecordResultOut = Schemas['DomainsDnsFixOutput']['record_result'];
export type AddressChange = Schemas['DnsAddressSetOutput'];

export const listZones = (signal?: AbortSignal) => runAction<Zones>('dns.zones_list', {}, signal);

const ZONE_STATE: Record<string, string> = { ok: 'Working', refused: 'Token refused', unreachable: 'Cloudflare did not answer' };
export const zoneState = (s: string) => ZONE_STATE[s] ?? s;
const SSL: Record<string, string> = { off: 'Off', flexible: 'Flexible', full: 'Full', strict: 'Full (strict)', origin_pull: 'Strict (SSL-only origin pull)' };
/** Absent: the token may not read the zone's settings, or the read failed. */
export const sslMode = (m: string | undefined) => (m ? (SSL[m] ?? m) : 'SSL mode not checked');

export const recordText = (r: { type: string; name: string; content: string }) => `${r.type} ${r.name} to ${r.content}`;

/** Where Cloudflare makes tokens, and how to limit one. */
export const TOKEN_PAGE = 'https://dash.cloudflare.com/profile/api-tokens';
export const RESTRICT_PAGE = 'https://developers.cloudflare.com/fundamentals/api/how-to/restrict-tokens/';
/** Copied from plan 0041, section 41-A: the permissions a zone's token needs. */
export const TOKEN_PERMISSIONS = [
	{ permission: 'Zone · DNS · Edit', use: 'records and DNS-01' },
	{ permission: 'Zone · Zone · Read', use: "finding the zone's and the account's id" },
	{ permission: 'Zone · Zone Settings · Read', use: 'the SSL mode warning; without it the page says "SSL mode not checked"' }
];

/** The stored zone that holds a name, the longest one first; none for a name outside every zone. */
export function zoneFor(name: string, zones: Zone[]): Zone | undefined {
	return zones.filter((z) => name === z.zone || name.endsWith(`.${z.zone}`)).sort((a, b) => b.zone.length - a.zone.length)[0];
}
/** A service's enrolled server; empty for the one ServerDock runs on, which services call "local". */
export const enrolled = (server: string | undefined) => (server && server !== 'local' ? server : '');
/** More than one level below the zone: Cloudflare's free certificate does not cover it. */
export const deepName = (name: string, zone: string) => name.endsWith(`.${zone}`) && name.slice(0, -zone.length - 1).includes('.');
export const DEEP_NAME = "Cloudflare's free certificate does not cover names more than one level below the zone; visitors get a certificate error without an advanced certificate.";

const RECORD_STATE: Record<string, string> = {
	creating: 'Not confirmed by Cloudflare yet',
	ok: 'In Cloudflare',
	missing: 'Missing in Cloudflare',
	changed_outside: 'Changed outside ServerDock, so left alone',
	delete_pending: 'Waiting to be deleted'
};
export const recordState = (s: string) => RECORD_STATE[s] ?? s;
/** The findings of a DNS check that "Fix it" answers. */
export const FIXABLE = ['dns_nxdomain', 'dns_none', 'dns_elsewhere', 'dns_aaaa_elsewhere'];

/** Whether a public address was entered for the server (empty: this one). Without one no record can be made. */
export function addressEntered(z: Zones, server: string): boolean {
	const a = server ? z.server_addresses?.find((x) => x.server === server) : z.address;
	return !!(a?.ipv4 || a?.ipv6);
}
/** Where that address is entered. */
export const addressPlace = (server: string) => (server ? { href: serverPath(server), text: `Public address on the page of ${server}` } : { href: '/settings/dns', text: 'Settings › DNS' });

/** What the confirmation of a removal says about a domain's records: which go and which stay. */
export function removalLines(records: { type: string; name: string; content: string; state: string }[], keep = false): string[] {
	const out: string[] = [];
	const goes = records.filter((r) => r.state !== 'changed_outside');
	const stays = records.filter((r) => r.state === 'changed_outside');
	if (goes.length && !keep) out.push(`ServerDock also deletes its DNS records at Cloudflare: ${goes.map(recordText).join('; ')}.`);
	if (stays.length) out.push(`These records were changed outside ServerDock, so they stay and you delete them by hand: ${stays.map(recordText).join('; ')}.`);
	return out;
}

/**
 * What to know before a name is put behind Cloudflare's proxy. `byDns`: the certificate comes by a DNS check, which the
 * proxy cannot disturb.
 */
export function proxyWarnings(zone: Zone | undefined, byDns: boolean, readAt: (t: string) => string): string[] {
	const out: string[] = [];
	if (zone) out.push(`The zone's SSL/TLS mode, as last read${zone.checked_at ? ` on ${readAt(zone.checked_at)}` : ''}: ${sslMode(zone.ssl_mode)}. Flexible or Off is refused, because it gives visitors a redirect loop. Full (strict) is safest.`);
	else out.push('ServerDock has no zone for this name, so it cannot read the SSL/TLS mode. Set it to Full (strict) in Cloudflare: Flexible or Off gives visitors a redirect loop.');
	if (byDns) out.push('The certificate then comes by a DNS check in this zone.');
	else {
		out.push('The certificate is still checked over HTTP, through the proxy. "Always Use HTTPS" does not stop renewal, but it can stop the first certificate under Full (strict), because Cloudflare refuses this server until it has one.');
		out.push('A challenge page or a firewall rule of Cloudflare on /.well-known/acme-challenge/ stops the certificate.');
	}
	out.push('Under Full (strict), visitors get error 526 until the first certificate is there.');
	return out;
}

/** The choice to keep records, in the dialogs that delete services. */
export const KEEP_OPTION = { label: "Keep ServerDock's DNS records at Cloudflare", hint: 'Checked: the records stay as they are and are no longer ServerDock’s. Unchecked: they are deleted with the domains.' };
/** What deleting these services does to their domains' records: nothing to say and no choice when they have none. */
export async function deletionRecords(services: string[]): Promise<{ lines: string[]; option?: typeof KEEP_OPTION }> {
	try {
		const list = await runAction<Schemas['DomainsListOutput']>('domains.list');
		const domains = list.domains.filter((d) => services.includes(d.service));
		// What a certificate of an own authority leaves on the server, deleted app or not.
		const keys = domains.filter((d) => d.site_certificate).map((d) => `The server of ${d.name} keeps the key it made for your own authority, and any certificate installed with it. If the server was taken over, revoke the certificate at your own authority.`);
		const records = domains.flatMap((d) => d.records ?? []);
		if (!records.length) return { lines: keys };
		return { lines: [...keys, ...removalLines(records), 'Records you made by hand stay: delete them yourself.'], option: KEEP_OPTION };
	} catch (e) {
		if (e instanceof ApiError && e.status === 401) throw e;
		return { lines: ['ServerDock could not read the DNS records of these domains. The ones it made are deleted with them, unless you keep them. A key made on a server for your own authority stays there.'], option: KEEP_OPTION };
	}
}

/** The name a wildcard stands below ("example.com" for "*.example.com"); empty for any other name. */
export const wildcardBase = (name: string) => (name.startsWith('*.') ? name.slice(2) : '');

/** What a server's DNS check lets it do, which removing a name or revoking the server does not take back. */
export const DNS_CHECK_STAYS = (server: string) =>
	`${server} keeps the certificates and keys it has, and for up to 30 days it can get new ones for names it proved by a DNS check. If you no longer trust it, revoke the certificates at Let's Encrypt, or add a CAA record.`;

/** Sends, and when the server lists names that the DNS check would also cover, asks and sends exactly that list back. */
export async function acceptingNames<T>(send: (accept: { accept_names?: string[] }) => Promise<T>, ask: (names: string[]) => Promise<boolean>): Promise<T> {
	let accept: { accept_names?: string[] } = {};
	for (let asked = 0; ; asked++) {
		try {
			return await send(accept);
		} catch (e) {
			const names = e instanceof ApiError && e.code === 'names_covered' ? (e.names ?? []) : undefined;
			// Twice at most: a list that changes again is shown as the server's refusal.
			if (!names || asked === 2) throw e;
			if (names.length && !(await ask(names))) throw new Cancelled();
			accept = names.length ? { accept_names: names } : {};
		}
	}
}

export const namesQuestion = (names: string[], confirm: string) => ({
	title: 'Also cover these names?',
	lines: [`A DNS check lets its server get certificates for every name below it, also for these names of apps on other servers: ${names.join(', ')}.`],
	confirm
});

/** The part of the guide that limits what a tunnel can reach. */
export const TUNNEL_GUIDE = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/guides/cloudflare-tunnel.md#close-it-with-firewall-rules';
const TUNNEL_STATUS: Record<string, string> = { connected: 'Connected', starting: 'Starting', not_connected: 'Not connected' };
export const tunnelStatus = (s: string | undefined) => (s ? (TUNNEL_STATUS[s] ?? s) : 'Not known');
const TUNNEL_STATE: Record<string, string> = { on: 'On', removing: 'Being removed, until the server has stopped cloudflared', lost: 'Its secret is gone: remove it and create a new one' };
export const tunnelState = (s: string | undefined) => (s ? (TUNNEL_STATE[s] ?? s) : 'Not known');

/** An address that visitors on the internet could reach: not loopback, private, shared or link-local. */
export const publicAddress = (a: string) => !/^(0\.|10\.|127\.|192\.168\.|169\.254\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|::1$|::$|f[cd]|fe80:)/i.test(a);

/** The server's words about a move, with its action and field names replaced by this page's buttons. */
export const moveText = (m: string) =>
	m
		.replace('domains.set_via tries now', '“Try again” does it now')
		.replace('domains.set_via changes it now', '“Update the record now” changes it now')
		.replace('finish with switch_now closes it anyway', '“Close the direct way anyway” does that')
		.replace('Set switch_now to change the record.', '“Switch now” changes the record.')
		.replace('switch_now does not wait', '“Switch now” does not wait')
		.replace('Finish closes it now', '“Finish now” closes it now');
