// Preview only: 90 days of example results. 0 fine, 1 some problems, 2 down most of the day, 3 no data.
export type Day = 0 | 1 | 2 | 3;
export function days(problems: number[] = [], down: number[] = [], since = 90): Day[] {
	return Array.from({ length: 90 }, (_, i) => {
		const ago = 89 - i;
		return ago >= since ? 3 : down.includes(ago) ? 2 : problems.includes(ago) ? 1 : 0;
	});
}
