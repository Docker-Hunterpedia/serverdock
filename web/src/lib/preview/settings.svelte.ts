// Preview only: the settings of one server.
export type SshKey = { name: string; type: string; print: string; used: string };

export const settings = $state({
	zone: 'UTC',
	panelUpdates: true,
	autoUpdates: true,
	autoDay: 'Sunday',
	autoHour: '03:00',
	autoRestart: true,
	terminalOn: false,
	terminalUser: 'deploy',
	passwordSignIn: false,
	swap: 0,
	folders: ['/srv/backups'],
	keys: [
		{ name: 'laptop', type: 'ed25519', print: 'SHA256:4qT9mWcX0b1N7sVfR2uKpLd8aZ3eJhY6', used: 'Today, 09:14' },
		{ name: 'build machine', type: 'RSA 4096', print: 'SHA256:pE5kR1vBn8QzT3xMc6WdJ0uHgF2yLsAo', used: '3 weeks ago' }
	] as SshKey[]
});

export const ZONES = ['UTC', 'Europe/Berlin', 'Europe/London', 'America/New_York', 'Asia/Dubai', 'Asia/Singapore'];
export const USERS = ['deploy', 'ubuntu', 'admin'];
