// Who is signed in and what the panel shows them (plan 0039, E): the session's `role` and `may`, read with every load of a
// shell page. Hiding is only for clarity: the server decides in every case.

export const me = $state({ username: '', role: 'admin' as 'admin' | 'member', may: null as string[] | null });

export function setMe(s: { user: { username: string }; role?: string; may?: string[] }) {
	me.username = s.user.username;
	me.role = s.role === 'member' ? 'member' : 'admin';
	// An administrator gets no list. A member without one may run nothing.
	me.may = me.role === 'member' ? (s.may ?? []) : null;
}

export const isAdmin = () => me.may === null;
export const can = (action: string) => me.may === null || me.may.includes(action);

/** The pages that are about deciding what exists: a member who opens one by its address is told so, and nothing is asked of the server. */
const ADMIN_PAGES = /^\/(adopt|docker|shield|servers|status-pages|moves|changes|compose|templates|settings\/(panel|dns|https|certificates|notifications|registries|builds|backups|maintenance|updates|housekeeping|servers|people|security\/server))(\/|$)|^\/(databases\/new|services\/(new|clone))\/?$|^\/services\/[^/]+\/[^/]+\/(settings|domains\/new|domains\/[^/]+\/certificate|move)\/?$/;

/** True when the page at this path is not for the person who is signed in. */
export const closed = (path: string) => me.may !== null && ADMIN_PAGES.test(path);

/** A folder of the server is mounted: a member then only redeploys and restarts (the server refuses the rest). */
export const usesServerFolder = (s: { volumes?: { kind: string }[] | null } | undefined) => !!s?.volumes?.some((v) => v.kind === 'bind');
/** The server's own words for it (internal/deploy/memberbind.go). */
export const FOLDER_REASON = 'This app uses a folder of the server: a new image needs an administrator. You can redeploy the version that is running.';
