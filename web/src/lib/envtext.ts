// The variables of a service as one text, NAME=value on each line (the Environment editor). Pure, so node can test it.
//
// A saved secret's value is not known here: its line holds KEPT in its place, which means "leave it as it is". Typing over the dots
// replaces it. What is sent is always built from the rows, never from the text.
import { looksSecret, parseDotenv, type Dotenv, type ImportItem } from './dotenv.ts';
import { isKept, type EnvProblems, type EnvRow } from './env.ts';

/** Stands for the value of a saved secret. */
export const KEPT = '••••••••';

/** A value as it has to be written to be read back the same. */
export function quote(v: string): string {
	if (v === '' || (v === v.trim() && !/^["'#]|\s#|[\r\n]/.test(v))) return v;
	if (!/['\r]/.test(v)) return `'${v}'`;
	return `"${v.replace(/[\\"$]/g, '\\$&').replace(/\r/g, '\\r').replace(/\n/g, '\\n')}"`;
}

export const lineOf = (r: EnvRow) => `${r.name}=${isKept(r) ? KEPT : quote(r.value)}`;
export const textFrom = (rows: EnvRow[]) => rows.map(lineOf).join('\n');

/** Which variables the user marked, or unmarked, as secret by hand. */
export type Marks = Record<string, boolean>;
export type EnvText = { rows: EnvRow[]; problems: Dotenv['problems'] };

/** The rows of a text. The key of a row is the number of its line. `loaded` are the saved rows: they say what is a saved secret. */
export function rowsFromText(text: string, loaded: EnvRow[], marks: Marks): EnvText {
	const read = parseDotenv(text);
	const saved = new Map(loaded.map((r) => [r.name, r]));
	const problems = [...read.problems, ...read.repeated.map((r) => ({ line: r.line, text: `${r.name} is on more than one line. Keep one of them.` }))];
	const rows = read.vars.map((v): EnvRow => {
		const was = saved.get(v.name);
		const secret = marks[v.name] ?? was?.secret ?? looksSecret(v.name, v.value);
		if (was?.wasSecret && v.value === KEPT) return { ...was, key: v.line, secret };
		if (was?.wasSecret ? v.value.includes('•') : v.value === KEPT)
			problems.push({ line: v.line, text: was ? `Part of the hidden value of ${v.name} was changed. Type the whole new value, or put ${KEPT} back to keep the saved one.` : `No saved value is known for ${v.name}. Type its value.` });
		return { key: v.line, name: v.name, saved: !!was, wasSecret: !!was?.wasSecret, secret, replacing: !!was?.wasSecret && secret, value: v.value };
	});
	return { rows, problems: problems.sort((a, b) => a.line - b.line) };
}

export type LineError = { line: number; text: string };
/** Everything that is wrong, by line; line 0 is the text as a whole. */
export const lineErrors = (read: EnvText, found: EnvProblems): LineError[] => [
	...read.problems,
	...read.rows.flatMap((r) => Object.values(found.rows[r.key] ?? {}).map((t) => ({ line: r.key, text: `${r.name}: ${t}` }))),
	...(found.form ? [{ line: 0, text: found.form }] : [])
];
/** The same as links of an error summary: every one of them goes to the one field. */
export const errorLinks = (id: string, errors: LineError[]) => errors.map((e) => ({ id, text: e.line ? `Line ${e.line}: ${e.text}` : e.text }));

/** The text with these values put in: a name that is there keeps its place, a new one goes to the end. */
export function putValues(text: string, values: { name: string; value: string }[]): string {
	const lines = text.split('\n');
	const at = new Map(parseDotenv(text).vars.map((v) => [v.name, v]));
	const added: string[] = [];
	const found = values.flatMap((v) => {
		const now = at.get(v.name);
		if (!now) added.push(`${v.name}=${quote(v.value)}`);
		return now ? [{ from: now.line - 1, count: now.end - now.line + 1, line: `${v.name}=${quote(v.value)}` }] : [];
	});
	for (const f of found.sort((a, b) => b.from - a.from)) lines.splice(f.from, f.count, f.line);
	const kept = lines.join('\n').replace(/\n+$/, '');
	return [...(kept ? [kept] : []), ...added].join('\n');
}

export const putImport = (text: string, items: ImportItem[]) => putValues(text, items.filter((i) => i.what !== 'same'));

export type Piece = { kind: 'name' | 'value' | 'note' | 'plain'; text: string };
/** The pieces of each line, to colour them. With hide, a value is drawn as dots. */
export function paint(text: string, hide: boolean): Piece[][] {
	const inValue = new Set<number>();
	for (const v of parseDotenv(text).vars) for (let n = v.line + 1; n <= v.end; n++) inValue.add(n);
	const value = (t: string): Piece => ({ kind: 'value', text: hide ? '•'.repeat(t.length) : t });
	return text.split('\n').map((line, i): Piece[] => {
		if (inValue.has(i + 1)) return [value(line)];
		if (/^\s*#/.test(line)) return [{ kind: 'note', text: line }];
		const eq = line.indexOf('=');
		if (eq < 0) return [{ kind: 'plain', text: hide ? '•'.repeat(line.length) : line }];
		return [{ kind: 'name', text: line.slice(0, eq) }, { kind: 'plain', text: '=' }, value(line.slice(eq + 1))];
	});
}
