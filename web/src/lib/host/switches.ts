// The switches of the server that more than one page offers: system updates and the terminal.
import { actionCall, runAction, type ActionInput, type ActionName } from '../api';
import type { Run } from './HostRun.svelte';

const job = <N extends ActionName>(name: N, input: ActionInput<N>) => runAction<{ job: number }>(...actionCall(name, input));

export const setUpdates = (on: boolean, onend: Run['onend']): Run => ({
	title: `Turn system updates from the dashboard ${on ? 'on' : 'off'} on this server?`,
	happens: on ? 'Administrators can install system updates and restart the server from here.' : 'The Updates tab only says that it is off. Updates are then installed on the server itself.',
	keeps: 'Nothing is installed or restarted now.',
	confirm: `Turn updates ${on ? 'on' : 'off'}`,
	code: 'recent',
	doing: `Turning system updates ${on ? 'on' : 'off'}`,
	steps: [{ label: 'Change the setting on the server', go: () => job('host.updates_set', { on }) }],
	done: `System updates from the dashboard are ${on ? 'on' : 'off'}.`,
	onend
});

export const terminalOff = (onend: Run['onend']): Run => ({
	title: 'Turn the terminal off on this server?',
	happens: 'Open terminals on the server close now, and none can be opened.',
	keeps: 'Nothing on the server is removed.',
	confirm: 'Turn terminal off',
	code: 'recent',
	doing: 'Turning the terminal off',
	steps: [{ label: 'Turn it off and close what is open', go: () => job('host.terminal_off', {}) }],
	done: 'The terminal is off.',
	onend
});

/** `root`: the account is root in practice, which is said and typed. */
export const terminalOn = (account: string, root: boolean, server: string, onend: Run['onend']): Run => ({
	title: 'Turn the terminal on on this server?',
	happens: `Administrators get a command line as the Linux user ${account}. Whoever takes over the dashboard can use it.`,
	warnings: root ? [`${account} is root or can become root without a password, so whoever uses the terminal can do anything on this server.`] : [],
	keeps: 'Each new terminal asks for a code again.',
	confirm: 'Turn terminal on',
	danger: true,
	code: 'own',
	...(root ? { typed: server } : {}),
	doing: 'Turning the terminal on',
	steps: [{ label: 'Turn it on and check its state', go: (code) => job('host.terminal_on', { account, code, ...(root ? { allow_root: true, server_name: server } : {}) }) }],
	done: `The terminal is on for the user ${account}.`,
	onend
});
