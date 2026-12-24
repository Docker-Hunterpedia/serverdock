// Words about a change of a database's version (plan 0042, D), used by the database's page and by its volumes.

/** What happens to the passwords in a kept volume that is put in use again. */
export function passwordWords(engine: string): string {
	if (engine === 'redis') return 'Redis takes today’s password.';
	return `The app’s user${engine === 'mysql' ? ' and MySQL’s root' : ''} get today’s password; other users in that volume keep their old ones.`;
}
