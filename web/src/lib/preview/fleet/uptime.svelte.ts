// Preview only (3D, uptime checks).
import { preview } from '../flags.svelte';
import { days, type Day } from './days';

export type Incident = { when: string; lasted: string; what: string };
export type Check = {
	id: string;
	name: string;
	kind: 'HTTP' | 'TCP';
	address: string;
	state: 'Up' | 'Down' | 'Paused' | 'Unknown';
	ms: number | null;
	cert: number | null;
	from: string;
	status: string;
	word: string;
	every: number;
	fails: number;
	oks: number;
	days: Day[];
	incidents: Incident[];
};

const base = { status: '200', word: '', every: 60, fails: 3, oks: 2 };
export const uptime = $state({
	/** One server only: it checks itself, so it cannot see its own outage. */
	single: false,
	checks: [
		{ ...base, id: 'shop', name: 'shop', kind: 'HTTP', address: 'https://shop.example.com', state: 'Up', ms: 182, cert: 61, from: 'web1', word: 'Add to cart', days: days([12, 40]), incidents: [{ when: '12 days ago', lasted: '7 minutes', what: 'Answered with error 502 during a deploy.' }, { when: '40 days ago', lasted: '22 minutes', what: 'Did not answer in 10 seconds.' }] },
		{ ...base, id: 'blog', name: 'blog', kind: 'HTTP', address: 'https://blog.example.com', state: 'Up', ms: 240, cert: 9, from: 'web1', days: days([3], [55]), incidents: [{ when: '3 days ago', lasted: '4 minutes', what: 'Answered with error 500.' }, { when: '55 days ago', lasted: '6 hours', what: 'Did not answer at all.' }] },
		{ ...base, id: 'internal', name: 'internal database', kind: 'TCP', address: 'db1.example.com:5432', state: 'Up', ms: 3, cert: null, from: 'web2', days: days([], [], 34), incidents: [] },
		{ ...base, id: 'docs', name: 'blog preview', kind: 'HTTP', address: 'https://preview.blog.example.com', state: 'Paused', ms: null, cert: 44, from: 'web1', days: days([20], [], 60), incidents: [] },
		{ ...base, id: 'api', name: 'shop API', kind: 'HTTP', address: 'https://api.example.com/health', state: 'Unknown', ms: null, cert: null, from: 'web2', days: days([], [], 0), incidents: [] }
	] as Check[]
});

/** What the page shows: with "Show the failure" the shop is down. */
export function seen(c: Check): Check {
	const down = preview.fail && c.id === 'shop' && c.state !== 'Paused';
	const from = uptime.single ? 'This server' : c.from;
	if (!down) return { ...c, from };
	return { ...c, from, state: 'Down', ms: null, days: [...c.days.slice(0, 89), 2], incidents: [{ when: 'Now', lasted: '12 minutes so far', what: 'Answers with error 503. 3 failures in a row, so you were told.' }, ...c.incidents] };
}
