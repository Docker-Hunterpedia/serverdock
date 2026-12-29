// Shared variables as NAME=value text, and back (plan 0051). Pure, so node can test it: what envLines writes,
// parseDotenv reads as the same values.
import { parseDotenv } from './dotenv.ts';

export type Pair = { name: string; value: string };

const plain = (v: string) => !/[\r\n"'\\#]|^\s|\s$/.test(v);
const quoted = (v: string) => `"${v.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\r/g, '\\r').replace(/\n/g, '\\n')}"`;

export const envLines = (vars: Pair[]) => vars.map((v) => `${v.name}=${plain(v.value) ? v.value : quoted(v.value)}`).join('\n');

/** What saving `text` changes against what was revealed, or why nothing can be saved. */
export function envChanges(before: Pair[], text: string): { set: Pair[]; remove: string[] } | { problem: string } {
	const read = parseDotenv(text);
	const bad = read.problems[0];
	if (bad) return { problem: `Line ${bad.line}: ${bad.text} Nothing was saved.` };
	const old = new Map(before.map((v) => [v.name, v.value]));
	const names = new Set(read.vars.map((v) => v.name));
	return {
		set: read.vars.filter((v) => old.get(v.name) !== v.value).map(({ name, value }) => ({ name, value })),
		remove: before.filter((v) => !names.has(v.name)).map((v) => v.name)
	};
}
