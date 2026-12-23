// Cloudflare DNS (plan 0041): the types of the dns.* actions and the words the pages use for them.
import { runAction } from './api';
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
