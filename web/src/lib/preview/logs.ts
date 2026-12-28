// Preview only: example journal lines.
export type Line = { time: string; level: 'info' | 'warn' | 'error'; text: string };

const L = (time: string, level: Line['level'], text: string): Line => ({ time, level, text });

export const SOURCES = [
	{ id: 'serverdock', label: 'ServerDock' },
	{ id: 'docker', label: 'Docker' },
	{ id: 'ssh', label: 'Sign-ins' },
	{ id: 'kernel', label: 'Kernel' },
	{ id: 'unit', label: 'A system service' }
];

export const LINES: Record<string, Line[]> = {
	serverdock: [
		L('14:02:11', 'info', 'Deploy 18 of shop/api started'),
		L('14:02:40', 'info', 'Image shop-api:18 built in 28.4 s'),
		L('14:02:52', 'error', 'Deploy 18 of shop/api failed: the app stopped after it reached its memory limit of 512 MB'),
		L('14:02:53', 'info', 'shop/api keeps running version 17'),
		L('14:10:00', 'info', 'Backup of ServerDock finished: 4.2 MB, sent to the S3 storage'),
		L('14:15:02', 'warn', 'Certificate of stats.example.com ends in 12 days; a renewal is planned for tonight'),
		L('14:20:31', 'info', 'Signed in: admin from 198.51.100.7'),
		L('14:31:09', 'info', 'Checked 9 services: 8 running, 1 exited')
	],
	docker: [
		L('13:58:04', 'info', 'Container shop-web-1 started'),
		L('14:02:52', 'warn', 'Container shop-api-18 was stopped by the memory limit (exit code 137)'),
		L('14:02:55', 'info', 'Container shop-api-18 removed'),
		L('14:12:19', 'info', 'Image pull of postgres:17 finished')
	],
	ssh: [
		L('11:04:37', 'info', 'Accepted public key for deploy from 198.51.100.7 port 51514: ED25519 SHA256:4qT9mWcX0b1N7sVfR2uKpLd8aZ3eJhY6'),
		L('12:40:02', 'warn', 'Failed password for root from 203.0.113.99 port 40210'),
		L('12:40:05', 'warn', 'Failed password for root from 203.0.113.99 port 40238'),
		L('12:40:09', 'warn', 'Disconnecting 203.0.113.99: too many authentication failures'),
		L('13:15:48', 'info', 'Invalid user admin from 2001:db8::5e1')
	],
	kernel: [
		L('09:00:12', 'info', 'veth7a21c3e: entered promiscuous mode'),
		L('14:02:52', 'error', 'Out of memory: killed process 41822 (node) in the group of shop-api-18, 524288 kB used'),
		L('14:02:52', 'info', 'br-shop: port 3 entered disabled state')
	],
	'certbot.timer': [
		L('06:00:00', 'info', 'Starting certbot renewal check'),
		L('06:00:04', 'error', 'Renewal of old.example.com failed: the domain does not point at this server'),
		L('06:00:04', 'error', 'certbot.service: Main process exited with status 1')
	],
	other: [L('09:00:03', 'info', 'Started'), L('14:00:00', 'info', 'Nothing new to report')]
};

/** What Follow adds, one at a time. */
export const NEW_LINES: Line[] = [
	L('14:32:00', 'info', 'Checked 9 services: 8 running, 1 exited'),
	L('14:32:21', 'info', 'Request to https://shop.example.com answered in 42 ms'),
	L('14:32:44', 'warn', 'Disk is 68 % full'),
	L('14:33:02', 'info', 'Scheduled job shop/api cleanup finished')
];
