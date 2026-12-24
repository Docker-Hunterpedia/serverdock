// Rules in words (plan 0040, C). A leaf file with no runtime imports, so a plain node test can load it.
import type { Rule } from './guard';

export const EU_EEA = 'AT, BE, BG, CY, CZ, DE, DK, EE, ES, FI, FR, GR, HR, HU, IE, IS, IT, LI, LT, LU, LV, MT, NL, NO, PL, PT, RO, SE, SI, SK';

export const PATH_PRESETS = [
	{ name: 'Sign-in', paths: '/login', per_min: 10 },
	{ name: 'Password reset', paths: '/password-reset', per_min: 5 },
	{ name: 'Contact form', paths: '/contact', per_min: 5 },
	{ name: 'Search', paths: '/search', per_min: 60 }
];

const ACTIONS: Record<string, string> = { allow: 'Always allow', only: 'Only these addresses', block: 'Block', limit: 'Limit', check: 'Browser check' };

export function ruleSummary(r: Rule, hidden = false): string {
	const m = r.match;
	const parts: string[] = [];
	if (m.cidrs?.length) parts.push(`addresses ${m.cidrs.join(', ')}`);
	else if (hidden && (r.action === 'only' || r.action === 'allow' || r.action === 'block')) parts.push('addresses not shown');
	if (m.paths?.length) parts.push(`paths ${m.paths.join(', ')}`);
	if (m.countries?.length) parts.push(`${m.countries_not ? 'every country except' : 'countries'} ${m.countries.join(', ')}`);
	if (m.networks?.length) parts.push(m.networks.map((n) => (n === 'tor' ? 'Tor exits' : 'hosting networks')).join(', '));
	if (m.methods?.length) parts.push(`methods ${m.methods.join(', ')}`);
	if (m.user_agent?.length) parts.push(`user agent with ${m.user_agent.join(' or ')}`);
	const act = Object.hasOwn(ACTIONS, r.action) ? ACTIONS[r.action] : r.action;
	return `${act}${r.per_min ? ` to ${r.per_min} a minute` : ''}${parts.length ? `: ${parts.join('; ')}` : ''}`;
}

const whole = (r: Rule) => `${ruleSummary(r)}; ${r.state || 'on'}; ${r.until ? `ends ${r.until}` : 'no end'}`;

/** What somebody else changed between two reads of a rule list. */
export function ruleDifferences(before: Rule[], after: Rule[]): string[] {
	const out: string[] = [];
	for (const r of after) {
		const old = before.find((x) => x.id === r.id);
		if (!old) out.push(`Added ${r.name}: ${ruleSummary(r)}.`);
		else if (old.name !== r.name || whole(old) !== whole(r)) out.push(`Changed ${r.name}: now ${whole(r)}.`);
	}
	for (const r of before) if (!after.some((x) => x.id === r.id)) out.push(`Removed ${r.name}.`);
	return out.length ? out : ['The rules themselves are the same: other settings of the protection changed.'];
}

/** Loopback or private addresses among them: everyone behind a proxy there would count as these. */
export const privateAddresses = (cidrs: string[]) => cidrs.some((c) => /^(127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|::1|f[cd][0-9a-f]{2}:)/i.test(c));
