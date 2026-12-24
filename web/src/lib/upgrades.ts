// Words about a change of a database's version (plan 0042, D), used by the database's page and by its volumes.

/** A note from the server as plain lines, however many it has. */
export const noteLines = (note: string | undefined): string[] => (note ?? '').split('\n').filter((l) => l.trim() !== '');
