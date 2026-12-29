// Who can reach whom (plan 0053 D5): the same rule as the server's `reaches`, held to the same table by both tests. Pure.
export type Member = { project: string; service: string };
export type Net = { shared: boolean; members: Member[] };

const has = (n: Net, m: Member) => n.members.some((x) => x.project === m.project && x.service === m.service);

/**
 * Whether two services reach each other: both on their project's network (in no network of their own), or in one
 * network together. A shared network does not take a service off its project network.
 */
export function reaches(a: Member, b: Member, nets: Net[]): boolean {
	const onDefault = (m: Member) => !nets.some((n) => !n.shared && has(n, m));
	if (a.project === b.project && onDefault(a) && onDefault(b)) return true;
	return nets.some((n) => has(n, a) && has(n, b));
}
