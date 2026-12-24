// Words about a change of a database's version (plan 0042, D), used by the database's page and by its volumes.

/** Said before a kept volume is put in use again; what was done is the server's note afterwards. */
export const OLD_PASSWORDS = 'The app’s own password is set to today’s; other users in that volume keep their old ones.';

/** A note from the server as plain lines, however many it has. */
export const noteLines = (note: string | undefined): string[] => (note ?? '').split('\n').filter((l) => l.trim() !== '');
