// Backup schedule presets (plan 0020 D5), pure so node can test them. Re-exported from databases.ts.

/** The backup schedule choices (plan 0020 D5): a UI over the cron field; the server is unchanged. */
export const PRESETS: { id: string; label: string; hint: string; cron: string }[] = [
	{ id: 'daily', label: 'Daily at 03:00', hint: '', cron: '0 3 * * *' },
	{ id: 'six', label: 'Every 6 hours', hint: '00:00, 06:00, 12:00 and 18:00', cron: '0 */6 * * *' },
	{ id: 'weekly', label: 'Weekly on Sunday at 03:00', hint: '', cron: '0 3 * * 0' },
	{ id: 'off', label: 'Off', hint: 'No scheduled backups', cron: '' }
];

/** The preset id an exact cron selects; anything else (`@daily` included) is Custom. Nothing is rewritten. */
export function presetOf(cron: string): string {
	const c = cron.trim();
	return PRESETS.find((p) => p.cron === c)?.id ?? 'custom';
}

/** The words for a saved schedule in the Databases list. */
export function scheduleWords(cron: string | undefined | null): string {
	const c = (cron ?? '').trim();
	if (c === '') return 'No schedule';
	const p = PRESETS.find((x) => x.cron === c);
	return p ? p.label : `Custom: ${c}`;
}
