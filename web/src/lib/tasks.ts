// Commands ServerDock runs beside an app (plan 0037): scheduled jobs and the commands around a deploy. Pure, so node can test it.
import type { components } from './api-types';
import type { Mark } from './mark';

type Schemas = components['schemas'];
export type CronJob = Schemas['CronListOutput']['jobs'][number];
export type TaskRun = Schemas['CronRunsOutput']['runs'][number];
export type OneOff = Schemas['ServicesCommandRunsOutput']['runs'][number];
export type TaskOutput = Schemas['ServicesCommandOutputOutput'];

const SHELL = ['/bin/sh', '-c'];

/** What the form edits: one line, run by a shell or split into a program and its arguments. */
export type CommandLine = { text: string; shell: boolean };

/** A saved argv as the form shows it. An argument with spaces or quotes is quoted so that splitting gives it back. */
export function lineOf(argv: string[] | undefined | null): CommandLine {
	if (!argv?.length) return { text: '', shell: true };
	if (argv.length === 3 && argv[0] === SHELL[0] && argv[1] === SHELL[1]) return { text: argv[2], shell: true };
	return { text: argv.map((a) => (a !== '' && !/[\s"'\\]/.test(a) ? a : `'${a.replaceAll("'", `'\\''`)}'`)).join(' '), shell: false };
}

/** The argv of a typed line; undefined when a quote is not closed. An empty line gives an empty list. */
export function argvOf({ text, shell }: CommandLine): string[] | undefined {
	if (!text.trim()) return [];
	if (shell) return [...SHELL, text.trim()];
	const out: string[] = [];
	let word: string | undefined;
	let quote = '';
	for (let i = 0; i < text.length; i++) {
		const c = text[i];
		if (quote) {
			if (c === quote) quote = '';
			else if (c === '\\' && quote === '"' && /["\\]/.test(text[i + 1] ?? '')) word += text[++i];
			else word += c;
		} else if (c === '"' || c === "'") {
			quote = c;
			word ??= '';
		} else if (/\s/.test(c)) {
			if (word !== undefined) out.push(word);
			word = undefined;
		} else word = (word ?? '') + (c === '\\' && i + 1 < text.length ? text[++i] : c);
	}
	if (quote) return undefined;
	if (word !== undefined) out.push(word);
	return out;
}

export const DAYS = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'];
export type When = { every: 'five' | 'quarter' | 'hour' | 'day' | 'week' | 'month' | 'custom'; time: string; day: string; cron: string };
const FIXED: Record<string, string> = { five: '*/5 * * * *', quarter: '*/15 * * * *', hour: '0 * * * *' };

/** The five fields of what the form says; undefined when the time is missing. */
export function cronOf(w: When): string | undefined {
	if (w.every === 'custom') return w.cron.trim() || undefined;
	if (FIXED[w.every]) return FIXED[w.every];
	const m = /^(\d\d):(\d\d)/.exec(w.time);
	if (!m) return undefined;
	const at = `${Number(m[2])} ${Number(m[1])}`;
	return w.every === 'day' ? `${at} * * *` : w.every === 'week' ? `${at} * * ${w.day}` : `${at} 1 * *`;
}

/** The form's fields for a saved schedule. Anything the form cannot say is Custom, unchanged. */
export function whenOf(cron: string): When {
	const w: When = { every: 'custom', time: '03:00', day: '1', cron };
	for (const [k, v] of Object.entries(FIXED)) if (cron === v) return { ...w, every: k as When['every'] };
	const m = /^(\d{1,2}) (\d{1,2}) (\*|1) \* (\*|[0-6])$/.exec(cron);
	if (!m || Number(m[1]) > 59 || Number(m[2]) > 23 || (m[3] === '1' && m[4] !== '*')) return w;
	w.time = `${m[2].padStart(2, '0')}:${m[1].padStart(2, '0')}`;
	if (m[4] !== '*') return { ...w, every: 'week', day: m[4] };
	return { ...w, every: m[3] === '1' ? 'month' : 'day' };
}

/** "Every day at 03:00"; a schedule the form cannot say is shown as it is. */
export function scheduleText(cron: string): string {
	const w = whenOf(cron);
	switch (w.every) {
		case 'five':
			return 'Every 5 minutes';
		case 'quarter':
			return 'Every 15 minutes';
		case 'hour':
			return 'Every hour';
		case 'day':
			return `Every day at ${w.time}`;
		case 'week':
			return `Every ${DAYS[Number(w.day)]} at ${w.time}`;
		case 'month':
			return `The 1st of every month at ${w.time}`;
		default:
			return cron;
	}
}

const STATES: Record<string, Mark> = {
	running: { symbol: '…', word: 'Running' },
	succeeded: { symbol: '✓', word: 'Succeeded' },
	failed: { icon: 'error', word: 'Failed' },
	timed_out: { icon: 'error', word: 'Took too long' },
	cancelled: { symbol: '—', word: 'Stopped' },
	skipped: { symbol: '—', word: 'Skipped' },
	missed: { icon: 'warn', word: 'Missed' }
};
/** The symbol and word of a run. A state this panel does not know is Unknown, never a success. */
export const runMark = (r: { state: string }): Mark => (Object.hasOwn(STATES, r.state) ? STATES[r.state] : { symbol: '◌', word: 'Unknown' });

/** "12 s", "3 min 5 s"; empty while it runs or when a time is missing. */
export function took(r: { started_at: string; finished_at?: string }): string {
	const s = Math.round((Date.parse(r.finished_at ?? '') - Date.parse(r.started_at)) / 1000);
	if (!(s >= 0)) return '';
	return s < 60 ? `${s} s` : `${Math.floor(s / 60)} min${s % 60 ? ` ${s % 60} s` : ''}`;
}
