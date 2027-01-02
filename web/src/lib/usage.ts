// CPU and memory beside a project or a container: the newest sample of metrics.top, asked once per load of a page.
// A figure that was not read is left out, never 0.
import type { Top } from './overview';

export type Use = {
	/** % of one core */
	cpu?: number;
	/** bytes */
	mem?: number;
	/** what the memory ring is a share of, in bytes; undefined draws no ring */
	of?: number;
	/** `of` is a limit and not the server's whole memory */
	limit?: boolean;
};

const num = (x: unknown): x is number => typeof x === 'number' && Number.isFinite(x);
const sum = (xs: (number | null | undefined)[]) => {
	const known = xs.filter(num);
	return known.length ? known.reduce((a, b) => a + b, 0) : undefined;
};

/** What the measured services of a project use together; undefined when none is measured. */
export function projectUse(top: Top | undefined, services: string[]): Use | undefined {
	const mine = (top?.items ?? []).filter((t) => services.includes(t.service));
	const cpu = sum(mine.map((t) => t.cpu_pct));
	const mem = sum(mine.map((t) => t.mem_bytes));
	return cpu === undefined && mem === undefined ? undefined : { cpu, mem, of: top?.mem_total_bytes ?? undefined };
}

/** What one container uses; undefined when it is not measured (ServerDock measures its own containers only). */
export function containerUse(top: Top | undefined, id: string): Use | undefined {
	const c = top?.containers?.find((x) => x.id === id);
	if (!c) return undefined;
	const limit = num(c.mem_limit_bytes) && c.mem_limit_bytes > 0 ? c.mem_limit_bytes : undefined;
	return { cpu: c.cpu_pct ?? undefined, mem: c.mem_bytes ?? undefined, of: limit ?? top?.mem_total_bytes ?? undefined, limit: limit !== undefined };
}
