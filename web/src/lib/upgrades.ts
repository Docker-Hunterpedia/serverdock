// Words about a change of a database's version (plan 0042, D), used by the database's page and by its volumes.

/** A note from the server as plain lines, however many it has. */
export const noteLines = (note: string | undefined): string[] => (note ?? '').split('\n').filter((l) => l.trim() !== '');

type Going = { kind: string; state: string; version: string };
/** What a Refresh says about an upgrade or its undo: running or waiting, or that it has ended. */
export function upgradeNews(before: Going | null | undefined, now: { upgrade?: Going | null; version?: string } | undefined): string {
	const what = (g: Going) => `The ${g.kind === 'undo' ? 'change' : 'upgrade'} to version ${g.version}`;
	const g = now?.upgrade;
	if (g) return `${what(g)} is ${g.state === 'running' ? 'running' : 'waiting to start'}. `;
	if (!before) return '';
	return `${what(before)} is no longer queued or running${now?.version ? `; the database is version ${now.version} now` : ''}. `;
}
