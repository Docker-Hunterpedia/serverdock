// Preview only: the server's system services.
export type Unit = {
	unit: string;
	name: string;
	about: string;
	state: 'Running' | 'Stopped' | 'Failed';
	memory: string;
	boot: boolean;
	important?: boolean;
	/** Why Stop is not offered. */
	keep?: string;
	/** What stopping or restarting does; `risky` ones need a code. */
	stop: string;
	restart: string;
	risky?: boolean;
};

export const units = $state<{ list: Unit[] }>({
	list: [
		{ unit: 'docker.service', name: 'Docker', about: 'Runs your apps', state: 'Running', memory: '182 MB', boot: true, important: true, risky: true, keep: 'No Stop: every app would stop.', stop: '', restart: 'Every app stops for tens of seconds, then starts again.' },
		{ unit: 'serverdock.service', name: 'ServerDock', about: 'This dashboard and your deploys', state: 'Running', memory: '38 MB', boot: true, important: true, risky: true, keep: 'No Stop: you would lose this dashboard.', stop: '', restart: 'The dashboard is away for about 10 seconds. Your apps keep running.' },
		{ unit: 'ssh.service', name: 'SSH', about: 'Lets you sign in with a terminal', state: 'Running', memory: '6 MB', boot: true, important: true, risky: true, keep: 'No Stop: you could lose your way in.', stop: '', restart: 'Open SSH sessions stay. New sign-ins wait a few seconds.' },
		{ unit: 'certbot.timer', name: 'certbot.timer', about: 'Renews certificates that are not ServerDock’s', state: 'Failed', memory: '0 MB', boot: true, stop: 'Those certificates are not renewed until it runs again.', restart: 'It runs its check again.' },
		{ unit: 'unattended-upgrades.service', name: 'unattended-upgrades', about: 'Installs security fixes by itself', state: 'Running', memory: '12 MB', boot: true, important: true, risky: true, stop: 'Security fixes are no longer installed by themselves.', restart: 'A fix that is being installed is finished first.' },
		{ unit: 'systemd-timesyncd.service', name: 'systemd-timesyncd', about: 'Keeps the clock right', state: 'Running', memory: '3 MB', boot: true, important: true, stop: 'The clock slowly drifts, and certificates and codes can fail.', restart: 'The clock is checked again.' },
		{ unit: 'cron.service', name: 'cron', about: 'Runs scheduled tasks of the system', state: 'Running', memory: '2 MB', boot: true, stop: 'Scheduled tasks of the system do not run until it starts again.', restart: 'A task due in that second may be skipped.' },
		{ unit: 'fail2ban.service', name: 'fail2ban', about: 'Blocks repeated failed sign-ins', state: 'Stopped', memory: '0 MB', boot: false, stop: 'Repeated failed sign-ins are no longer blocked.', restart: 'The list of blocked addresses is read again.' }
	]
});

export const failedUnits = () => units.list.filter((u) => u.state === 'Failed');
