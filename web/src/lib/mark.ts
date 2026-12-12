// The mark of a state (plan 0025 D2): a status icon or a plain glyph, plus the word that carries the meaning.
// The five status icons are in StatusIcon.svelte; the other glyphs (● ◇ ○ ✕ ◌ …) stay as text until a follow-up plan.
export type IconName = 'error' | 'warn' | 'high' | 'info' | 'ok';
export type Mark = { symbol?: string; icon?: IconName; word: string };
