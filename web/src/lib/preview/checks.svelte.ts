// Preview only: the result of "Check everything".
export type Check = {
	name: string;
	state: 'ok' | 'warn' | 'error' | 'unknown';
	text: string;
	/** What Fix does, and what is true afterwards. */
	fix?: { steps: string[]; after: string; risky?: string };
};

export const checks = $state<{ at: string; groups: { name: string; lines: Check[] }[] }>({
	at: 'Today, 14:30',
	groups: [
		{
			name: 'ServerDock',
			lines: [
				{ name: 'Version', state: 'warn', text: 'ServerDock 0.3.0 is out; this server runs 0.2.0.', fix: { steps: ['Downloading', 'Checking the signature', 'Backing up', 'Restarting'], after: 'ServerDock 0.3.0 is running.', risky: 'The dashboard is away for about 10 seconds. Your apps keep running.' } },
				{ name: 'Its own files', state: 'ok', text: 'They match the signed release.' },
				{ name: 'Backup', state: 'ok', text: 'The last backup was made today at 03:00.' }
			]
		},
		{
			name: 'Docker',
			lines: [
				{ name: 'Docker', state: 'ok', text: 'Docker 29.1 is running.' },
				{ name: 'Apps', state: 'warn', text: 'internal/admin has exited; the other 8 services run.', fix: { steps: ['Starting internal/admin', 'Checking that it answers'], after: 'All 9 services are running.' } }
			]
		},
		{
			name: 'Network',
			lines: [
				{ name: 'Ports 80 and 443', state: 'ok', text: 'Both answer from the internet.' },
				{ name: 'DNS', state: 'ok', text: 'Every domain points at this server.' },
				{ name: 'IPv6', state: 'unknown', text: 'The server has no IPv6 address to test from.' }
			]
		},
		{
			name: 'Security',
			lines: [
				{ name: 'Firewall', state: 'error', text: 'No firewall is on, so every open port can be reached from the internet.', fix: { steps: ['Writing the rules', 'Turning the firewall on', 'Checking that you can still connect'], after: 'The firewall is on and lets in ports 22, 80 and 443.', risky: 'It lets in ports 22, 80 and 443 and closes the rest.' } },
				{ name: 'Security updates', state: 'warn', text: '3 security updates are waiting.', fix: { steps: ['Downloading', 'Installing', 'Checking the apps'], after: 'The 3 security updates are installed.', risky: 'The updates are installed; your apps keep running.' } },
				{ name: 'SSH', state: 'ok', text: 'Password sign-in is off.' }
			]
		},
		{
			name: 'Disk',
			lines: [
				{ name: 'Free space', state: 'ok', text: '12.8 GB of 40 GB is free.' },
				{ name: 'Failed services', state: 'error', text: 'certbot.timer failed to run.', fix: { steps: ['Starting certbot.timer', 'Checking its state'], after: 'certbot.timer is running.' } }
			]
		}
	]
});
