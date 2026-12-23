// Runs before the router starts: an invitation's token leaves the address bar before anything can record the address (the
// router keeps the address it was opened with in history.state). No imports: this is part of every page's first load. The
// join page takes the token from here, once (lib/invite.ts).
if (location.pathname === '/join' && location.hash) {
	(window as unknown as { sdInvite?: string }).sdInvite = location.hash.slice(1);
	history.replaceState(history.state, '', '/join');
}
