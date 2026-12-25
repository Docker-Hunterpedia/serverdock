// Reading a .env file into the variables editor (plan 0037). Pure, so node can test it. Nothing here saves anything: the rows it
// returns are what the user sees and can still change before Save variables. Values are never logged and never put in a message.
import { blankRow, isKept, type EnvRow } from './env.ts';

export type DotenvVar = { name: string; value: string; line: number };
export type Dotenv = { vars: DotenvVar[]; problems: { line: number; text: string }[] };

const ESCAPES: Record<string, string> = { n: '\n', r: '\r', t: '\t', '"': '"', '\\': '\\', $: '$' };

/**
 * NAME=value lines as docker compose and the usual dotenv libraries read them: blank lines and # comments are skipped, "export " is
 * allowed, a quoted value may span lines, "…" knows \n and friends, '…' is taken as it is, and an unquoted value ends at " #".
 * $OTHER is not filled in: it is kept as written. A name given twice keeps its last value.
 */
export function parseDotenv(text: string): Dotenv {
	const lines = text.replace(/^\uFEFF/, '').split(/\r\n|\n|\r/);
	const vars = new Map<string, DotenvVar>();
	const problems: Dotenv['problems'] = [];
	for (let i = 0; i < lines.length; i++) {
		const line = i + 1;
		if (/^\s*(#|$)/.test(lines[i])) continue;
		const m = /^\s*(?:export\s+)?([^=\s]+)\s*=\s*(.*)$/.exec(lines[i]);
		if (!m) {
			problems.push({ line, text: 'This is not a NAME=value line.' });
			continue;
		}
		const name = m[1];
		let value = m[2];
		const q = value[0];
		if (q === '"' || q === "'") {
			const close = q === '"' ? /^"((?:[^"\\]|\\[^])*)"\s*(?:#.*)?$/ : /^'([^']*)'\s*(?:#.*)?$/;
			let end = i;
			let hit = close.exec(value);
			while (!hit && end + 1 < lines.length) {
				value += '\n' + lines[++end];
				hit = close.exec(value);
			}
			if (!hit) {
				problems.push({ line, text: 'The quote is not closed, or text follows it.' });
				continue;
			}
			i = end;
			value = q === '"' ? hit[1].replace(/\\([^])/g, (all, c: string) => ESCAPES[c] ?? all) : hit[1];
		} else value = value.replace(/(^|\s+)#.*$/, '').trimEnd();
		if (!/^[A-Za-z_][A-Za-z0-9_]{0,127}$/.test(name)) problems.push({ line, text: 'The name may only have letters, digits and _, and starts with a letter or _.' });
		else if (/^sd_/i.test(name)) problems.push({ line, text: `${name} is left out: names starting with SD_ are set by ServerDock.` });
		else {
			vars.delete(name);
			vars.set(name, { name, value, line });
		}
	}
	return { vars: [...vars.values()], problems };
}

// Values that are a secret whatever they are called: known token shapes, a private key, a URL with a password.
// The scheme's length is bounded: without that, one long word costs the square of its length.
const SECRET_VALUE = /gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_.-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|-----BEGIN [A-Z0-9 ]*PRIVATE KEY|xox[abprs]-[A-Za-z0-9-]{10,}|(?:sk|rk)_live_[A-Za-z0-9]{10,}|[A-Za-z][A-Za-z0-9+.-]{0,30}:\/\/[^/\s:@]*:[^/\s@]+@/;

/** A name that usually holds a secret, or a value that is one, long enough to be kept as one: Secret starts ticked, and the user can untick it. */
export const looksSecret = (name: string, value: string) => (/PASS|PWD|SECRET|TOKEN|KEY|CREDENTIAL|PRIVATE|DSN|DATABASE_URL|REDIS_URL/i.test(name) || SECRET_VALUE.test(value)) && new TextEncoder().encode(value).length >= 8;

export type ImportItem = DotenvVar & { what: 'new' | 'changed' | 'same' | 'secret' };
/** What each variable does to the rows in the editor. The value of a saved secret is not known here, so it can only be "replaced". */
export function planImport(rows: EnvRow[], vars: DotenvVar[]): ImportItem[] {
	const by = new Map(rows.map((r) => [r.name, r]));
	return vars.map((v) => {
		const r = by.get(v.name);
		return { ...v, what: !r ? 'new' : isKept(r) ? 'secret' : r.value === v.value ? 'same' : 'changed' };
	});
}

/** The rows after the import: changed values in place, new ones at the end, everything else untouched. */
export function applyImport(rows: EnvRow[], items: ImportItem[]): EnvRow[] {
	const by = new Map(items.map((v) => [v.name, v]));
	const out = rows.map((r) => {
		const v = by.get(r.name);
		if (!v || v.what === 'same') return r;
		return { ...r, value: v.value, replacing: r.replacing || v.what === 'secret' };
	});
	for (const v of items) if (v.what === 'new') out.push({ ...blankRow(), name: v.name, value: v.value, secret: looksSecret(v.name, v.value) });
	return out;
}
