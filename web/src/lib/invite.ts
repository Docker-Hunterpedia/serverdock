// The token of an invitation link, handed over once. It is read from the URL fragment and removed from the address at once
// (src/hooks.client.ts on a load, here for a link reached inside the app), and lives in memory only.
export function takeInviteToken(): string {
	const held = window as unknown as { sdInvite?: string };
	let token = held.sdInvite ?? '';
	delete held.sdInvite;
	if (location.hash) {
		token = location.hash.slice(1);
		history.replaceState(history.state, '', '/join');
	}
	return token;
}
