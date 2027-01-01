import data from '../data/benchmarks.json' with { type: 'json' };

export type BenchRow = (typeof data.tableA)[number];
export const TABLE_A: BenchRow[] = data.tableA;
export const TABLE_B: BenchRow[] = data.tableB;
export const NOT_MEASURED = data.notMeasured;
export const AS_OF = data.asOf;

/** One Table A row by id. The build fails on an unknown id, so a renamed row cannot silently blank a figure. */
export function rowA(id: string): BenchRow {
	const row = TABLE_A.find((r) => r.id === id);
	if (!row) throw new Error(`benchmarks.json has no Table A row "${id}"`);
	return row;
}

/**
 * The integer at the start of a displayed value ("0, in 3 of 3 runs" gives 0, "20 stages, 3 runs" gives 20).
 * It throws when there is none, so a reworded row fails the build instead of printing a wrong figure.
 */
export function leadingInteger(value: string): number {
	const m = /^\d+/.exec(value);
	if (!m) throw new Error(`benchmarks.json: "${value}" does not start with an integer`);
	return Number(m[0]);
}

/**
 * The source line under the Home number band (plan 0014 R4-7 rule 6): a fixed phrase per row id. Only the date
 * comes from the data. A row id with no phrase here fails the build.
 */
export const BAND_SOURCE_PHRASES: Record<string, string> = {
	'idle-ram': 'Idle memory: our benchmark, run by hand',
	'idle-cpu': 'Idle CPU: our CI benchmark',
	'zero-downtime': 'Blue-green deploys under load: our integration test rig',
	'crash-points': 'Crash points: our kill -9 test suite, 3 runs',
};

export interface BandSource { phrase: string; date: string | null; }

/** The source-line pieces for the band's row ids, in order, without repeats (idle RAM and CPU share one). */
export function bandSources(ids: string[], rows: BenchRow[] = TABLE_A): BandSource[] {
	const out: BandSource[] = [];
	for (const id of ids) {
		const phrase = BAND_SOURCE_PHRASES[id];
		if (phrase === undefined) throw new Error(`the number band has no source phrase for row "${id}"`);
		const row = rows.find((r) => r.id === id);
		if (!row) throw new Error(`benchmarks.json has no Table A row "${id}"`);
		const date = row.date ?? null;
		if (!out.some((o) => o.phrase === phrase && o.date === date)) out.push({ phrase, date });
	}
	return out;
}
