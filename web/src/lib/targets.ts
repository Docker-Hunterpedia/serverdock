// Backup targets (plan 0042, A): S3, a folder on this server, SFTP. No secret is ever read back: the server says only that one
// is stored, and an empty field on Save keeps it.
import type { ActionInput } from './api';
import type { components } from './api-types';

export type Targets = components['schemas']['BackupsTargetsOutput'];
export type Target = Targets['targets'][number];
export type TargetSet = ActionInput<'backups.target_set'>;
export type Probe = components['schemas']['BackupsTargetProbeHostOutput'];
export type Kind = 's3' | 'local' | 'sftp';

export const KINDS: Record<Kind, string> = { s3: 'S3', local: 'A folder on this server', sftp: 'SFTP' };
export const kindWord = (k: string | undefined) => KINDS[k as Kind] ?? k ?? '';
export const LOCAL_SENTENCE = 'A copy on this server is lost together with the server or its disk.';
/** Where its copies are, in one line. */
export function placeWords(t: Target): string {
	if (t.kind === 'local') return t.dir ?? '';
	if (t.kind === 'sftp') return `${t.user}@${t.host}:${t.port ?? 22}${t.folder ? `, folder ${t.folder}` : ''}`;
	return `${t.endpoint}, bucket ${t.bucket}${t.prefix ? `, folder ${t.prefix}` : ''}`;
}

export const copiesWords = (n = 0) => (n === 0 ? 'No copies' : n === 1 ? '1 copy' : `${n} copies`);
export const nameOf = (t: Target) => t.name ?? kindWord(t.kind);

export type TargetUse = components['schemas']['BackupsTargetUseOutput'];
/** The copies that did not move with the choice, and where they are. */
export const leftWords = (left: TargetUse['left']) =>
	left.map((l) => ` ${copiesWords(l.copies)} ${l.copies === 1 ? 'stays' : 'stay'} at ${l.name} (${l.place}): still restorable, and not cleaned up automatically.`).join('');

export type Draft = {
	kind: Kind;
	name: string;
	endpoint: string;
	region: string;
	bucket: string;
	prefix: string;
	access_key: string;
	secret_key: string;
	path_style: boolean;
	allow_http: boolean;
	allow_private: boolean;
	dir: string;
	host: string;
	port: string;
	user: string;
	folder: string;
	auth: 'key' | 'password';
	password: string;
};

export const draftOf = (t?: Target): Draft => ({
	kind: (t?.kind as Kind) ?? 's3',
	name: t?.name ?? '',
	endpoint: t?.endpoint ?? '',
	region: t?.region ?? '',
	bucket: t?.bucket ?? '',
	prefix: t?.prefix ?? '',
	access_key: t?.access_key ?? '',
	secret_key: '',
	path_style: t ? t.path_style : true,
	allow_http: !!t?.allow_http,
	allow_private: !!t?.allow_private,
	dir: t?.dir ?? '',
	host: t?.host ?? '',
	port: String(t?.port ?? 22),
	user: t?.user ?? '',
	folder: t?.folder ?? '',
	auth: t?.auth === 'password' ? 'password' : 'key',
	password: ''
});

export const LABELS: Partial<Record<keyof Draft, string>> = {
	name: 'Name', endpoint: 'Endpoint', region: 'Region', bucket: 'Bucket', prefix: 'Folder in the bucket', access_key: 'Access key',
	secret_key: 'Secret key', dir: 'Folder on this server', host: 'Server', port: 'Port', user: 'User name', folder: 'Folder on the server', password: 'Password'
};

/** The same SFTP server, user and host key as saved: only then may a stored secret stay. */
export const sameSftp = (t: Target | undefined, d: Draft, fingerprint: string | undefined) =>
	!!t && t.host === d.host.trim() && (t.port ?? 22) === Number(d.port || 22) && t.user === d.user.trim() && t.auth === d.auth && t.fingerprint === fingerprint;

export type Errors = Partial<Record<keyof Draft, string>>;

/** What the form is missing. `keeps`: the stored secret stays when the field is empty. */
export function check(d: Draft, keeps: boolean): Errors {
	const e: Errors = {};
	if (!d.name.trim() || d.name.trim().length > 64) e.name = 'A name of up to 64 characters.';
	if (d.kind === 's3') {
		const ep = d.endpoint.trim();
		if (!/^https?:\/\/[^/\s?#@]+\/?$/.test(ep)) e.endpoint = 'The address only, for example https://s3.eu-central-1.amazonaws.com. No path.';
		else if (ep.startsWith('http://') && !d.allow_http) e.endpoint = 'Use https, or tick Allow plain http for a local test service.';
		if (!/^[a-z0-9][a-z0-9-]{0,62}$/.test(d.region.trim())) e.region = 'For example eu-central-1 (MinIO: us-east-1).';
		if (!/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test(d.bucket.trim())) e.bucket = '3 to 63 lowercase letters, digits, dots and hyphens.';
		if (d.prefix.trim() && !/^([A-Za-z0-9][A-Za-z0-9._-]{0,62}\/){1,4}$/.test(d.prefix.trim())) e.prefix = 'Folder names ending in /, for example servers/web1/.';
		if (d.access_key.trim().length < 3) e.access_key = 'Enter the access key.';
		if (!(keeps && !d.secret_key) && (d.secret_key.length < 8 || d.secret_key.length > 256)) e.secret_key = 'Enter the secret key (8 to 256 characters).';
	} else if (d.kind === 'local') {
		if (d.dir.trim() && !d.dir.trim().startsWith('/')) e.dir = 'An absolute path, or empty for the default folder.';
	} else {
		if (!d.host.trim() || /[\s/[\]]/.test(d.host.trim())) e.host = 'A name or an IP address, without a port.';
		if (!/^\d+$/.test(d.port) || Number(d.port) < 1 || Number(d.port) > 65535) e.port = 'A number from 1 to 65535.';
		if (!/^[A-Za-z0-9._@-]+$/.test(d.user.trim())) e.user = 'Letters, digits, . _ @ and -.';
		if (d.auth === 'password' && !(keeps && !d.password) && !d.password) e.password = 'Enter the password.';
	}
	return e;
}

export function toInput(d: Draft, id: number | undefined, keeps: boolean, hostKey: string): TargetSet {
	const base = { ...(id ? { id } : {}), name: d.name.trim(), kind: d.kind };
	if (d.kind === 'local') return { ...base, dir: d.dir.trim() };
	if (d.kind === 'sftp')
		return {
			...base,
			host: d.host.trim(),
			port: Number(d.port),
			user: d.user.trim(),
			folder: d.folder.trim(),
			auth: d.auth,
			host_key: hostKey,
			allow_private: d.allow_private,
			...(keeps && !d.password ? { keep_secret: true } : d.auth === 'password' ? { password: d.password } : {})
		};
	return {
		...base,
		endpoint: d.endpoint.trim(),
		region: d.region.trim(),
		bucket: d.bucket.trim(),
		prefix: d.prefix.trim(),
		access_key: d.access_key.trim(),
		path_style: d.path_style,
		allow_http: d.allow_http,
		allow_private: d.allow_private,
		...(keeps && !d.secret_key ? { keep_secret: true } : { secret_key: d.secret_key })
	};
}
