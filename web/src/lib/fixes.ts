// What the panel offers on a server warning: the button of the page that fixes it, or, when that button cannot be used,
// the command for the server and why. The button only navigates: the page it opens asks and runs.
import type { HostStatus } from './hostupdates';

export type Fix = {
	button?: { href: string; label: string; /** Said after the label, to tell the link apart. */ sr?: string };
	/** Why there is no button, with the command to use instead (shown with the command as code). */
	note?: string;
};

export const UPDATES_HREF = '/settings/updates#server-updates';
export const DISK_HREF = '/settings/housekeeping#disk-use';

/** What the Server (Linux) updates card says when it has no buttons. */
export const HOST_OFF = {
	off: 'Turned off on this server. Turn on: sudo serverdock host-updates enable',
	not_set_up: 'Not set up on this server yet. Run sudo serverdock upgrade on the server.',
	unavailable: 'Not available on this system (it needs Debian or Ubuntu, installed with sudo).'
};

const KINDS: Record<string, { label: string; direct: string }> = {
	updates: { label: 'Install updates', direct: 'update from the server with sudo apt upgrade' },
	'restart-needed': { label: 'Restart server', direct: 'restart from the server with sudo reboot' }
};
const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/**
 * The fix of a ShieldDock check that warns, or undefined for every other check or state. `host` is the answer of
 * host.updates_status; undefined means it could not be read.
 */
export function hostFix(check: { id: string; state: string }, host: HostStatus | undefined): Fix | undefined {
	const k = Object.hasOwn(KINDS, check.id) ? KINDS[check.id] : undefined;
	if (!k || check.state !== 'warning') return undefined;
	const direct = `${cap(k.direct)}.`;
	if (!host) return { note: `Could not read whether the panel can do this. ${direct}` };
	// The card needs the server's name to confirm: without it, it offers neither button.
	if (host.state === 'on') return host.hostname ? { button: { href: UPDATES_HREF, label: k.label } } : { note: `The server name is unknown, so the panel cannot confirm it. ${direct}` };
	if (host.state === 'off') return { note: `Server updates from the panel are turned off. Turn them on with sudo serverdock host-updates enable, or ${k.direct}.` };
	if (host.state === 'not_set_up') return { note: HOST_OFF.not_set_up };
	return { note: `${HOST_OFF.unavailable} ${direct}` };
}

/** Low disk space: Housekeeping is always there for who is shown this warning. */
export function diskFix(check: { id: string; state: string }): Fix | undefined {
	if ((check.id !== 'disk-data' && check.id !== 'disk-docker') || (check.state !== 'warning' && check.state !== 'problem')) return undefined;
	return { button: { href: DISK_HREF, label: 'Clean up', sr: ' disk space' } };
}
