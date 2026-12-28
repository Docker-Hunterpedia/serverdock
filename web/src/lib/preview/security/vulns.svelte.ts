// Preview only (phase 3, C1): known security problems in the system packages of two servers. The ids are made up.
import { updates } from '../updates.svelte';

export type Priority = 'Critical' | 'High' | 'Medium' | 'Low';
export type Fix = 'update' | 'pro' | 'none';
export type Vuln = {
	id: string;
	pkg: string;
	cve: string;
	what: string;
	priority: Priority;
	/** On CISA's list of problems used in real attacks, since this day. */
	attacked?: string;
	installed: string;
	fixed?: string;
	fix: Fix;
};

const LOCAL: Vuln[] = [
	{ id: 'k', pkg: 'linux-image-generic', cve: 'CVE-2026-00001', what: 'A user or app already on the server could take full control of it.', priority: 'High', attacked: '18 Dec 2026', installed: '6.8.0-49.49', fixed: '6.8.0-51.52', fix: 'update' },
	{ id: 'i', pkg: 'imagemagick', cve: 'CVE-2026-00002', what: 'A crafted picture could run commands when it is converted.', priority: 'Medium', attacked: '2 Dec 2026', installed: '8:6.9.12.98+dfsg1-5.2build2', fix: 'pro' },
	{ id: 's', pkg: 'openssh-server', cve: 'CVE-2026-00003', what: 'Someone on the network could make SSH stop answering.', priority: 'High', installed: '1:9.6p1-3ubuntu13.5', fixed: '1:9.6p1-3ubuntu13.8', fix: 'update' },
	{ id: 'o', pkg: 'openssl', cve: 'CVE-2026-00004', what: 'A crafted connection could crash a program that uses encryption.', priority: 'Medium', installed: '3.0.13-0ubuntu3.4', fixed: '3.0.13-0ubuntu3.5', fix: 'update' },
	{ id: 'r', pkg: 'redis-server', cve: 'CVE-2026-00005', what: 'Someone who can send commands to Redis could run code on the server.', priority: 'High', installed: '5:7.0.15-1build2', fix: 'pro' },
	{ id: 'v', pkg: 'vim', cve: 'CVE-2026-00006', what: 'Opening a crafted file could crash the editor.', priority: 'Low', installed: '2:9.1.0016-1ubuntu7', fix: 'none' }
];
const WEB1: Vuln[] = [
	{ id: 'o', pkg: 'openssl', cve: 'CVE-2026-00004', what: 'A crafted connection could crash a program that uses encryption.', priority: 'Medium', installed: '3.0.13-0ubuntu3.4', fixed: '3.0.13-0ubuntu3.5', fix: 'update' },
	{ id: 'r', pkg: 'redis-server', cve: 'CVE-2026-00005', what: 'Someone who can send commands to Redis could run code on the server.', priority: 'High', installed: '5:7.0.15-1build2', fix: 'pro' },
	{ id: 'v', pkg: 'vim', cve: 'CVE-2026-00006', what: 'Opening a crafted file could crash the editor.', priority: 'Low', installed: '2:9.1.0016-1ubuntu7', fix: 'none' }
];

export type ServerId = 'local' | 'web1';
export const SERVERS: [ServerId, string][] = [
	['local', 'This server'],
	['web1', 'web1']
];

export const vulns = $state({ server: 'local' as ServerId, web1Installed: false, checked: 'Today, 06:00' });

/** True while the fix is downloaded but waits for a restart. */
export const needsRestart = (server: ServerId, v: Vuln) => server === 'local' && v.pkg.startsWith('linux-') && !updates.packages.some((p) => p.name === v.pkg) && updates.restartNeeded;

const ORDER: Priority[] = ['Critical', 'High', 'Medium', 'Low'];

export function problems(server: ServerId): Vuln[] {
	const list =
		server === 'web1'
			? WEB1.filter((v) => !(vulns.web1Installed && v.fix === 'update'))
			: LOCAL.filter((v) => v.fix !== 'update' || updates.packages.some((p) => p.name === v.pkg) || needsRestart(server, v));
	return list.sort((a, b) => Number(!!b.attacked) - Number(!!a.attacked) || ORDER.indexOf(a.priority) - ORDER.indexOf(b.priority));
}
export const fixable = (server: ServerId) => problems(server).filter((v) => v.fix === 'update' && !needsRestart(server, v));
