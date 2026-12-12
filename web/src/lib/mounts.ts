// Storage rows and resource limits in the SPA (plan 0005 step 14): the shapes the browser checks before
// it asks for a fresh code (the server stays the authority, internal/policy/mounts.go), and what each
// row says about what is saved.
import type { Mount } from './services';
import type { IconName, Mark } from './mark';

export const MAX_MOUNTS = 10;
export const MIN_MEMORY_MB = 32;
// The same caps as the server's shape check (2^30 MB, 1024 CPUs): nothing can overflow.
export const MAX_MEMORY_MB = 1 << 30;
export const MAX_CPUS = 1024;

/** One row of the Storage table. `state` is what is saved, said in words and a symbol. */
export type MountRow = {
	key: number;
	kind: 'volume' | 'bind';
	/** volume: the short name */
	name: string;
	/** bind: the host path */
	path: string;
	target: string;
	read_only: boolean;
	/** attached: in the live deploy. saved: saved, not in the live deploy yet. added: not saved. removed: unsaved removal. detached: removed by the last save, data kept. */
	state: 'attached' | 'saved' | 'unknown' | 'added' | 'removed' | 'detached';
};

let nextKey = 1;
export const rowFromMount = (m: Mount, state: MountRow['state']): MountRow => ({
	key: nextKey++,
	kind: m.kind === 'bind' ? 'bind' : 'volume',
	name: m.name ?? '',
	path: m.path ?? '',
	target: m.target,
	read_only: !!m.read_only,
	state
});
export const newRow = (kind: 'volume' | 'bind', source: string, target: string, readOnly: boolean): MountRow => ({
	key: nextKey++,
	kind,
	name: kind === 'volume' ? source : '',
	path: kind === 'bind' ? source : '',
	target,
	read_only: readOnly,
	state: 'added'
});

export const sourceOf = (r: MountRow) => (r.kind === 'bind' ? r.path : r.name);
export const sameMount = (a: Pick<MountRow, 'kind' | 'name' | 'path' | 'target' | 'read_only'>, b: Pick<Mount, 'kind' | 'name' | 'path' | 'target' | 'read_only'>) =>
	a.kind === b.kind && (a.kind === 'bind' ? a.path === (b.path ?? '') : a.name === (b.name ?? '')) && a.target === b.target && a.read_only === !!b.read_only;

export const STATE_WORDS: Record<MountRow['state'], Mark> = {
	attached: { symbol: '●', word: 'Attached' },
	saved: { symbol: '◆', word: 'Saved, applies at next deploy' },
	unknown: { symbol: '◌', word: 'Unknown: could not check it against the live deploy' },
	added: { symbol: '○', word: 'Added, not saved' },
	removed: { icon: 'warn', word: 'Removed, not saved' },
	detached: { symbol: '⊘', word: 'Detached, data kept' }
};

/** Rows that go to services.set_volumes: everything except removed and detached ones. */
export const keptRows = (rows: MountRow[]) => rows.filter((r) => r.state !== 'removed' && r.state !== 'detached');
export const isDirty = (rows: MountRow[]) => rows.some((r) => r.state === 'added' || r.state === 'removed');

export function volumesFor(rows: MountRow[]) {
	return keptRows(rows).map((r) => ({
		kind: r.kind,
		...(r.kind === 'volume' ? { name: r.name } : { path: r.path }),
		target: r.target,
		...(r.read_only ? { read_only: true } : {})
	}));
}

// ---- shapes (internal/policy/mounts.go) ----
export function checkVolumeName(s: string): string {
	if (s === '' || s.length > 30 || !/^[a-z]/.test(s)) return 'Use 1 to 30 characters, starting with a lowercase letter.';
	if (!/^[a-z0-9-]+$/.test(s)) return 'Use lowercase letters, digits and - only.';
	return '';
}
export function checkTarget(p: string): string {
	if (p.length === 0 || p.length > 255 || p[0] !== '/') return 'Enter an absolute path, for example /data.';
	// eslint-disable-next-line no-control-regex
	if (/[\u0000- \u007f-￿:]/.test(p)) return 'Use printable ASCII only, without spaces or :.';
	if (p === '/' || /(^|\/)\.{1,2}(\/|$)/.test(p) || p.includes('//') || p.endsWith('/')) return 'Use a clean path: no //, no . or .. parts, no trailing /, and not just /.';
	for (const bad of ['/proc', '/sys', '/dev']) if (p === bad || p.startsWith(bad + '/')) return `A mount may not be ${bad} or under it.`;
	return '';
}
export function checkBindSource(p: string): string {
	if (p.length === 0 || p.length > 255 || p[0] !== '/') return 'Enter an absolute path on this server, for example /srv/serverdock/binds/site.';
	if (/[,:]/.test(p)) return 'The path may not contain , or :.';
	// eslint-disable-next-line no-control-regex
	if (/[\u0000-\u001f\u007f]/.test(p)) return 'The path holds printable characters only.';
	if (p === '/' || /(^|\/)\.{1,2}(\/|$)/.test(p) || p.includes('//') || p.endsWith('/')) return 'Use a clean path: no //, no . or .. parts and no trailing /.';
	return '';
}

// ---- resources ----

/** Memory in MB from the field: undefined when empty, a number, or an error text. */
export function parseMemory(v: string, hostMB?: number): { value?: number; error?: string } {
	const t = v.trim();
	if (t === '') return {};
	if (!/^\d{1,10}$/.test(t)) return { error: `Enter a whole number of MB, at least ${MIN_MEMORY_MB}.` };
	const n = Number(t);
	if (n < MIN_MEMORY_MB) return { error: `Use at least ${MIN_MEMORY_MB} MB.` };
	if (n > MAX_MEMORY_MB) return { error: 'That is more memory than any server has.' };
	if (hostMB && n > hostMB) return { error: `Over this server's total of ${hostMB.toLocaleString('en-US')} MB. Use ${MIN_MEMORY_MB} to ${hostMB.toLocaleString('en-US')}.` };
	return { value: n };
}

/** CPUs from the field ("0.5") as thousandths: undefined when empty, a number, or an error text. */
export function parseCpus(v: string, hostCpus?: number): { milli?: number; error?: string } {
	const t = v.trim().replace(',', '.');
	if (t === '') return {};
	const range = hostCpus ? `between 0.05 and ${hostCpus} CPUs` : 'of at least 0.05';
	if (!/^\d{1,4}(\.\d{1,3})?$/.test(t)) return { error: `Use steps of 0.05, ${range}.` };
	const milli = Math.round(Number(t) * 1000);
	if (milli < 50 || milli % 50 !== 0) return { error: `Use steps of 0.05, ${range}.` };
	if (milli > MAX_CPUS * 1000) return { error: 'That is more CPUs than any server has.' };
	if (hostCpus && milli > hostCpus * 1000) return { error: `Over this server's ${hostCpus} ${hostCpus === 1 ? 'CPU' : 'CPUs'}. Use steps of 0.05, ${range}.` };
	return { milli };
}
