// Preview only (phase 3, C3). A change to who can sign in is kept only when the person says so in time, so the
// countdown lives here and goes on when another tab is opened.
import { settings } from '../settings.svelte';

// The server settings preview starts with passwords off; this flow is about turning them off.
settings.passwordSignIn = true;

export type Blocker = 'none' | 'fail2ban' | 'crowdsec';
export const ssh = $state({ root: true, blocker: 'none' as Blocker, left: 0, waiting: '', said: '' });

let timer: ReturnType<typeof setInterval> | undefined;
let undo: (() => void) | undefined;

export function apply(what: string, change: () => void, revert: () => void) {
	change();
	undo = revert;
	ssh.waiting = what;
	ssh.said = '';
	ssh.left = 60;
	clearInterval(timer);
	timer = setInterval(() => {
		if (--ssh.left <= 0) back('Time ran out. The old SSH settings are back.');
	}, 1000);
}
export function keep() {
	clearInterval(timer);
	undo = undefined;
	ssh.waiting = '';
	ssh.said = 'The change is kept.';
}
export function back(said = 'The old SSH settings are back.') {
	clearInterval(timer);
	undo?.();
	undo = undefined;
	ssh.waiting = '';
	ssh.said = said;
}
