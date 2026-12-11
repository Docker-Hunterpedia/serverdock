// Auto-update policies in the SPA (plan 0021 D15): the words for a policy, its window and its last result.
// Every state is a word with a glyph (the glyph is decoration); nothing relies on colour.
import type { components } from './api-types';
import { absolute } from './time';

export type AutoUpdate = NonNullable<components['schemas']['ServicesAutoUpdateSetOutput']['auto_update']>;

const two = (n: number) => String(n).padStart(2, '0');
/** Minutes after midnight as 03:00. */
export const hhmm = (m: number) => `${two(Math.floor(m / 60))}:${two(m % 60)}`;
/** 03:00 as minutes after midnight; NaN when it is not a time. */
export const toMinutes = (s: string) => (/^([01]\d|2[0-3]):[0-5]\d$/.test(s) ? +s.slice(0, 2) * 60 + +s.slice(3) : NaN);
export const windowText = (w?: { start: number; end: number; tz: string } | null) => (w ? `${hhmm(w.start)}–${hhmm(w.end)} ${w.tz}` : 'any time');
export const levelWord = (l?: string) => (l === 'minor' ? 'Minor' : 'Patch');

const WORDS: Record<string, string> = { succeeded: '● succeeded', rolled_back: '✕ rolled back', failed: '✕ failed', running: '◌ running now', superseded: '◌ replaced by your deploy' };
/** "1.2.3 → 1.2.4 ✕ rolled back (2026-12-10 03:02 UTC)": a last result (the glyph is part of the word, never alone). */
export const lastText = (l: NonNullable<AutoUpdate['last']>) => `${l.from && l.to ? `${l.from} → ${l.to} ` : ''}${WORDS[l.outcome] ?? `◌ ${l.outcome}`} (${absolute(l.at)})`;
