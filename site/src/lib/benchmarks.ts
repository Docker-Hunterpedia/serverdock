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
