// Preview only: what the head and the overview of a server's page show.
import { settings } from './settings.svelte';

export type ServerInfo = { label: string; host: string; address: string; upDays: number; usage: { name: string; value: string; detail: string }[] };

const SERVERS: Record<string, ServerInfo> = {
	local: {
		label: 'This server',
		host: 'panel.example.com',
		address: '203.0.113.20',
		upDays: 9,
		usage: [
			{ name: 'CPU', value: '14 %', detail: '2 cores' },
			{ name: 'Memory', value: '612 MB', detail: 'of 1.9 GB' },
			{ name: 'Disk', value: '68 %', detail: '12.8 GB free' },
			{ name: 'Load', value: '0.32', detail: 'last 5 minutes' },
			{ name: 'Apps', value: '9', detail: 'all running' }
		]
	},
	web1: {
		label: 'web1',
		host: 'web1.example.com',
		address: '198.51.100.12',
		upDays: 31,
		usage: [
			{ name: 'CPU', value: '3 %', detail: '4 cores' },
			{ name: 'Memory', value: '1.1 GB', detail: 'of 3.8 GB' },
			{ name: 'Disk', value: '41 %', detail: '47 GB free' },
			{ name: 'Load', value: '0.08', detail: 'last 5 minutes' },
			{ name: 'Apps', value: '2', detail: 'all running' }
		]
	}
};

export const serverInfo = (name: string): ServerInfo => SERVERS[name] ?? { ...SERVERS.web1, label: name, host: `${name}.example.com`, address: '198.51.100.20' };

/** "14:32 UTC", in the zone chosen under Settings. */
export const serverTime = (now: Date) =>
	new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', timeZone: settings.zone, timeZoneName: 'short' }).format(now);

/** The overview hides the head when the server is gone. */
export const head = $state({ hidden: false });
