// Who uses whom in a project, as columns: a service stands to the left of what it uses. Pure, so node can test it.
export type Link = { from: string; to: string; names: string[] };

/** The names in columns, from the ones nobody uses to the ones that use nothing; and the names with no link at all. */
export function columnsOf(names: string[], links: Link[]): { columns: string[][]; alone: string[] } {
	const known = links.filter((l) => l.from !== l.to && names.includes(l.from) && names.includes(l.to));
	const linked = names.filter((n) => known.some((l) => l.from === n || l.to === n));
	const depth = new Map(linked.map((n) => [n, 0]));
	// Each round moves what is used one column to the right of its user. Services that use each other would go on for ever, so
	// there are no more rounds, and no more columns, than services.
	for (let round = 1; round < linked.length; round++)
		for (const l of known) {
			const next = Math.min(depth.get(l.from)! + 1, linked.length - 1);
			if (depth.get(l.to)! < next && !reaches(known, l.to, l.from)) depth.set(l.to, next);
		}
	const columns: string[][] = [];
	for (const n of linked) (columns[depth.get(n)!] ??= []).push(n);
	return { columns: columns.filter(Boolean), alone: names.filter((n) => !linked.includes(n)) };
}

function reaches(links: Link[], from: string, to: string): boolean {
	const seen = new Set([from]);
	for (const n of seen) for (const l of links) if (l.from === n) seen.add(l.to);
	return seen.has(to);
}
