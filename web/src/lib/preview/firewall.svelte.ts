// Preview only: the server's firewall. A change is kept only when the person says so in time, so the countdown lives
// here and goes on when another tab is opened.
export type Reach = 'Open' | 'Local only' | 'Closed';
export type Rules = { on: boolean; ssh: 'everybody' | 'these'; addresses: string; app: Reach };

export const firewall = $state({
	now: { on: false, ssh: 'everybody', addresses: '198.51.100.7', app: 'Open' } as Rules,
	/** The rules to go back to while a change waits for "Keep". */
	before: null as Rules | null,
	left: 0,
	said: ''
});

let timer: ReturnType<typeof setInterval> | undefined;

export function apply(next: Rules) {
	firewall.before = { ...firewall.now };
	firewall.now = next;
	firewall.said = '';
	firewall.left = 60;
	clearInterval(timer);
	timer = setInterval(() => {
		if (--firewall.left <= 0) back('Time ran out. The old rules are back.');
	}, 1000);
}
export function keep() {
	clearInterval(timer);
	firewall.before = null;
	firewall.said = 'The change is kept.';
}
export function back(said = 'The old rules are back.') {
	clearInterval(timer);
	if (firewall.before) firewall.now = firewall.before;
	firewall.before = null;
	firewall.said = said;
}

export const rulesOf = (r: Rules): string[] =>
	r.on
		? [
				...(r.ssh === 'everybody' ? ['allow  22/tcp   from anywhere  (SSH)'] : r.addresses.split(/[\s,]+/).filter(Boolean).map((a) => `allow  22/tcp   from ${a}  (SSH)`)),
				'allow  80/tcp   from anywhere  (web)',
				'allow  443      from anywhere  (web)',
				'deny   everything else coming in',
				'allow  everything going out'
			]
		: ['firewall off'];
