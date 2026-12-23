// Environment variables in the SPA (plan 0005 step 13): the row model the editor works on,
// the checks the browser can make before it sends anything (the server stays the authority),
// the request body, and how a server refusal is mapped back to a row.
//
// A saved secret's value never reaches this model: services.env_get does not return it, and
// the row only ever holds what the user typed. A revealed value lives in the page, in memory,
// until Hide, a save, a reload or leaving the page; it is never put in storage or in history.
import type { components } from './api-types';

type Schemas = components['schemas'];
export type EnvGet = Schemas['ServicesEnvGetOutput'];
export type EnvSetInput = Schemas['ServicesEnvSetInput'];
export type EnvSetOutput = Schemas['ServicesEnvSetOutput'];
export type EnvRevealOutput = Schemas['ServicesEnvRevealOutput'];
export type EnvVarIn = EnvSetInput['vars'][number];

export const ENV_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/architecture.md';
export const ENV_RECOVER_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/security.md';

/** The rules of policy.ValidateEnvSet (internal/policy/env.go). Keep in step. */
export const MAX_VARS = 100;
export const MAX_NAME = 128;
export const MIN_SECRET_BYTES = 8;
export const MAX_ENV_BYTES = 24 << 10;
// The four context variables at their longest (policy.ContextEnvMax) as the server encodes them: the cap includes them.
const CONTEXT_MAX = ['SD_DEPLOY_ID=' + '9'.repeat(18), 'SD_ENV=production', 'SD_FQDN=' + 'a'.repeat(253), 'SD_COMMIT=' + 'f'.repeat(64)];

/** The context variables the server adds to every container (the page lists them read-only). SD_ENV is the environment of
 *  the service's project (plan 0039). */
export const contextVars = (environment = 'production'): { name: string; value: string; note?: string }[] => [
	{ name: 'SD_DEPLOY_ID', value: "The deploy's number, set at each deploy" },
	{ name: 'SD_ENV', value: environment, note: 'Running containers keep the old value until their next deploy.' },
	{ name: 'SD_FQDN', value: 'Empty until domains arrive (M4a)' },
	{ name: 'SD_COMMIT', value: 'Empty until git builds arrive (M5)' }
];

export type EnvRow = {
	/** A number no other row has had in this page: keys elements and errors. */
	key: number;
	name: string;
	/** The row is in the loaded version: its name cannot be edited. */
	saved: boolean;
	/** The row was a secret when it was loaded (its value is not known here). */
	wasSecret: boolean;
	/** The Secret checkbox. */
	secret: boolean;
	/** A saved secret whose new value is being typed (Replace). */
	replacing: boolean;
	/** A plain value (saved or typed); for a secret, only what was typed. */
	value: string;
};

let nextKey = 1;
export const newKey = () => nextKey++;

/** One row per variable of the loaded version. */
export function rowsFrom(vars: EnvGet['vars']): EnvRow[] {
	return vars.map((v) => ({ key: newKey(), name: v.name, saved: true, wasSecret: v.secret, secret: v.secret, replacing: false, value: v.secret ? '' : (v.value ?? '') }));
}

/** The id of a row's name or value input (the error summary links to it). */
export const envFieldId = (idp: string, key: number, field: 'name' | 'value') => `${idp}-${field === 'name' ? 'name' : 'val'}-${key}`;

export const blankRow = (): EnvRow => ({ key: newKey(), name: '', saved: false, wasSecret: false, secret: false, replacing: false, value: '' });

/** A saved secret that is kept as it is: its value is not in the page and is not sent. */
export const isKept = (r: EnvRow) => r.saved && r.wasSecret && r.secret && !r.replacing;

/** The value of this row is typed text (so it shows as typed text, or masked): not a kept secret. */
export const hasTypedValue = (r: EnvRow) => !isKept(r);

const encoder = new TextEncoder();
export const byteLength = (s: string) => encoder.encode(s).length;

export type RowErrors = { name?: string; value?: string };
export type EnvProblems = {
	rows: Record<number, RowErrors>;
	/** One line per problem, for the summary: which row and what. */
	summary: { key: number | null; field: 'name' | 'value' | 'form'; text: string }[];
	/** A problem with the set as a whole (too many, too large). */
	form?: string;
};

const NAME_RE = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/;
// NUL and C0 controls other than tab, line feed and carriage return are refused (policy.ValidateEnvValue).
// eslint-disable-next-line no-control-regex
const CONTROL_RE = /[\u0000-\u0008\u000b\u000c\u000e-\u001f]/;

const label = (r: EnvRow, n: number) => (r.name ? r.name : `new variable ${n}`);

/** The size the server measures: the Env array as JSON (HTML escaping on, so "<" costs 6 bytes), with the context variables at their longest. */
export function encodedSize(entries: string[]): number {
	const json = JSON.stringify([...entries, ...CONTEXT_MAX]).replace(/[<>&\u2028\u2029]/g, (c) => '\\u' + c.charCodeAt(0).toString(16).padStart(4, '0'));
	return byteLength(json);
}

/**
 * Checks what the browser can check. A kept secret's size is not known here, so the size check only counts
 * what is visible: it can say "too large" with certainty, never "small enough" (the server decides that).
 */
export function checkRows(rows: EnvRow[]): EnvProblems {
	const out: EnvProblems = { rows: {}, summary: [] };
	const add = (r: EnvRow, n: number, field: 'name' | 'value', text: string) => {
		out.rows[r.key] = { ...out.rows[r.key], [field]: text };
		out.summary.push({ key: r.key, field, text: `Variable ${n}${r.name ? ` (${r.name})` : ''}: ${text.replace(/\.$/, '').replace(/^./, (c) => c.toLowerCase())}` });
	};
	const seen = new Map<string, number>();
	const entries: string[] = [];
	rows.forEach((r, i) => {
		const n = i + 1;
		if (!r.saved) {
			if (r.name.trim() === '') add(r, n, 'name', 'Enter a name.');
			else if (!NAME_RE.test(r.name)) add(r, n, 'name', `Use letters, digits and _ only, starting with a letter or _ (at most ${MAX_NAME} characters).`);
			else if (/^sd_/i.test(r.name)) add(r, n, 'name', 'Names starting with SD_ are set by ServerDock. Choose another name.');
		}
		if (r.name && seen.has(r.name)) add(r, n, 'name', 'Another variable already has this name.');
		else if (r.name) seen.set(r.name, n);
		if (isKept(r)) return;
		if (r.value && CONTROL_RE.test(r.value)) add(r, n, 'value', 'This value has a control character that is not allowed.');
		else if (!r.secret && r.saved && r.wasSecret && r.value === '') add(r, n, 'value', 'Enter the value: the saved secret cannot be kept as a plain variable.');
		else if (r.secret && byteLength(r.value) < MIN_SECRET_BYTES) {
			add(r, n, 'value', r.replacing || r.wasSecret ? `Enter the new value: a secret needs at least ${MIN_SECRET_BYTES} characters.` : `A secret needs at least ${MIN_SECRET_BYTES} characters.`);
		}
		if (r.name) entries.push(`${r.name}=${r.value}`);
	});
	if (rows.length > MAX_VARS) {
		out.form = `At most ${MAX_VARS} variables. Remove some.`;
		out.summary.push({ key: null, field: 'form', text: out.form });
	} else {
		const size = encodedSize(entries);
		if (size > MAX_ENV_BYTES) {
			out.form = `Together the variables are ${(size / 1024).toFixed(1)} KiB; at most ${MAX_ENV_BYTES >> 10} KiB are allowed. Remove or shorten some, or mount a file as a volume instead.`;
			out.summary.push({ key: null, field: 'form', text: `Total size ${(size / 1024).toFixed(1)} KiB is over the ${MAX_ENV_BYTES >> 10} KiB limit` });
		}
	}
	return out;
}

export const hasProblems = (p: EnvProblems) => p.summary.length > 0;

/** The services.env_set variables for these rows. A kept secret sends no value; everything else sends what the row holds. */
export function varsFor(rows: EnvRow[]): EnvVarIn[] {
	return rows.map((r) => (isKept(r) ? { name: r.name, secret: true, keep: true } : { name: r.name, secret: r.secret, value: r.value }));
}

/** services.create's env: new rows only (nothing is saved yet, so nothing is kept). */
export const createVars = (rows: EnvRow[]): EnvVarIn[] => rows.filter((r) => r.name.trim() !== '' || r.value !== '').map((r) => ({ name: r.name, secret: r.secret, value: r.value }));

/** How many rows differ from the loaded version, in words for the reload confirmation. */
export function changeCount(rows: EnvRow[], loaded: EnvRow[]): { changed: number; added: number; removed: number } {
	const by = new Map(loaded.map((r) => [r.name, r]));
	let changed = 0;
	let added = 0;
	for (const r of rows) {
		const was = by.get(r.name);
		if (!r.saved || !was) added++;
		else if (r.secret !== was.secret || (!r.secret && r.value !== was.value) || (r.secret && r.replacing)) changed++;
	}
	const names = new Set(rows.filter((r) => r.saved).map((r) => r.name));
	const removed = loaded.filter((r) => !names.has(r.name)).length;
	return { changed, added, removed };
}

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
/** "1 changed value and 1 new variable". */
export function changeText(c: { changed: number; added: number; removed: number }): string {
	const parts: string[] = [];
	if (c.changed) parts.push(plural(c.changed, 'changed value', 'changed values'));
	if (c.added) parts.push(plural(c.added, 'new variable', 'new variables'));
	if (c.removed) parts.push(plural(c.removed, 'removed variable', 'removed variables'));
	return parts.length ? parts.join(' and ').replace(/ and ([^]*?) and /, ', $1 and ') : 'nothing';
}

/** Names and plain values only (typed secrets are never copied): "NAME=value" lines. */
export function copyableChanges(rows: EnvRow[]): string {
	return rows
		.filter((r) => r.name && !r.secret)
		.map((r) => `${r.name}=${r.value}`)
		.join('\n');
}

/**
 * Maps a server refusal of services.env_set or services.create back to a row. The server names the variable
 * ("variable \"NAME\": ...") and never echoes a value; a refusal that names none stays a message of the whole form.
 */
export function mapServerError(message: string, rows: EnvRow[]): { key: number | null; field: 'name' | 'value' | 'form'; text: string } {
	const m = /variable "([^"]*)"[:\s]+(.*)$/i.exec(message);
	if (m) {
		const row = rows.find((r) => r.name === m[1]);
		if (row) {
			const rest = m[2];
			const isName = /name|reserved|SD_|set twice/i.test(rest);
			return { key: row.key, field: isName ? 'name' : 'value', text: sentence(rest) };
		}
	}
	if (/over the \d+ KiB limit/.test(message)) return { key: null, field: 'form', text: sentence(message) + ' Remove or shorten some, or mount a file as a volume instead.' };
	return { key: null, field: 'form', text: sentence(message) };
}

function sentence(t: string): string {
	const s = t.trim().replace(/^[a-z_.]+:\s+/, '');
	if (!s) return '';
	const c = s[0].toUpperCase() + s.slice(1);
	return /[.!?]$/.test(c) ? c : c + '.';
}

/** The text a refused paste says: a one-line field cannot keep line breaks, and silently dropping them would change the value. */
export const MULTILINE_PASTE = 'This value has more than one line. This field takes one line: use a one-line form of the value (for example base64).';
