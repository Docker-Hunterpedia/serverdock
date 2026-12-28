// Preview only: the server's system updates.
export type Package = { name: string; from: string; to: string; security: boolean };

export const updates = $state({
	packages: [
		{ name: 'openssl', from: '3.0.13-0ubuntu3.4', to: '3.0.13-0ubuntu3.5', security: true },
		{ name: 'openssh-server', from: '9.6p1-3ubuntu13.5', to: '9.6p1-3ubuntu13.8', security: true },
		{ name: 'linux-image-generic', from: '6.8.0-49.49', to: '6.8.0-51.52', security: true },
		{ name: 'curl', from: '8.5.0-2ubuntu10.4', to: '8.5.0-2ubuntu10.6', security: false },
		{ name: 'tzdata', from: '2026a-0ubuntu1', to: '2026b-0ubuntu1', security: false }
	] as Package[],
	restartNeeded: false,
	interrupted: false,
	history: [
		{ when: '21 Dec, 03:02', what: '4 security updates, installed by themselves', ok: true },
		{ when: '12 Dec, 17:40', what: '11 updates, installed by you', ok: true },
		{ when: '30 Nov, 03:01', what: '2 security updates, stopped part way and repaired', ok: false }
	]
});

export const securityCount = () => updates.packages.filter((p) => p.security).length;
