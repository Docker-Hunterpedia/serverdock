import { absolute } from './time';
// The words of the restore page (plan 0054).
import type { operations as Ops } from './api-types';

type Out<N extends keyof Ops> = Ops[N] extends { responses: { 200: { content: { 'application/json': { data?: infer D } } } } } ? NonNullable<D> : never;

export type RestoreStatus = Out<'state.restore_status'>;
export type RestoreSources = Out<'state.restore_sources'>;
export type TryView = NonNullable<RestoreStatus['try']>;
export type Comparison = NonNullable<TryView['comparison']>;
export type Source = 'storage' | 'server' | 'upload' | 'kept';

export const TRY_STEPS = { fetch: 'Fetching the backup', check: 'Checking it can be read', compare: 'Comparing it with today' } as const;
export const RESTORE_STEPS = [
	{ id: 'check', label: 'Checking the backup' },
	{ id: 'wait', label: 'Waiting for running jobs' },
	{ id: 'prepare', label: 'Preparing the restored state' },
	{ id: 'restart', label: 'Restarting ServerDock' }
];

/** The way back on the server, as typed: the command refuses while ServerDock runs. */
export const GO_BACK_LINES = ['sudo systemctl stop serverdock', 'sudo -u serverdock serverdock state back', 'sudo systemctl start serverdock'];
/** What to run where the dashboard cannot restore. */
export const CONSOLE_RESTORE_LINES = ['sudo systemctl stop serverdock', 'sudo -u serverdock serverdock state restore FILE', 'sudo systemctl start serverdock'];

type Named = { name: string; why?: string };
export type Group = { title: string; items: string[]; warn?: boolean; note?: string };

const named = (l: Named[] | null | undefined) => (l ?? []).map((n) => (n.why ? `${n.name}: ${n.why}` : n.name));

/** The result of a practice run as titled lists; empty ones are left out. */
export function groups(c: Comparison): Group[] {
	const all: Group[] = [
		{ title: 'What would change', items: (c.counts ?? []).map((x) => `${x.what}: ${x.now} now, ${x.backup} after`) },
		{ title: 'Would open to more people', items: named(c.opens), warn: true },
		{ title: 'How you reach the dashboard', items: c.panel ?? [], warn: true },
		{ title: 'People who can sign in again', items: c.come_back ?? [], warn: true, note: 'They were removed after this backup.' },
		{ title: 'Roles that differ', items: named(c.role_changes), warn: true },
		{ title: 'Different password, authenticator, passkey or recovery codes', items: c.credentials ?? [], warn: true },
		{ title: 'Can no longer sign in', items: c.lost_sign_in ?? [], warn: true, note: 'You may be one of them.' },
		{ title: 'Who can sign in afterwards', items: c.sign_in?.length ? named(c.sign_in) : ['Nobody'] },
		{ title: 'Not reachable until you deploy them again', items: c.deployed_since ?? [], warn: true, note: 'Their containers keep running and their data is not changed.' },
		{ title: 'Apps not in this backup', items: c.added_apps ?? [], warn: true, note: 'They keep running outside ServerDock, without their domain.' },
		{ title: 'Projects not in this backup', items: c.added_projects ?? [] },
		{ title: 'Servers not in this backup', items: c.added_servers ?? [], note: 'Connect them again afterwards.' },
		{ title: 'Apps that come back, stopped', items: c.deleted_since ?? [], note: 'Their data is not in this backup.' },
		{ title: 'Servers that will be disconnected', items: c.revoked_servers ?? [], warn: true, note: 'Connect them again afterwards.' },
		{ title: 'Servers that cannot be checked', items: c.unchecked_servers ?? [], warn: true }
	];
	return all.filter((g) => g.items.length > 0);
}

/** What a restore or going back loses, said before it is confirmed. */
export const lostSentence = (back: boolean, made: string | null | undefined) =>
	`Everything changed in ServerDock since ${back ? 'the restore' : made ? absolute(made) : 'the backup was made'} is lost: settings, projects, accounts and passwords.`;

/** What is true after every restore. */
export const ALWAYS = [
	'Everyone signs in again, and API tokens stop working.',
	'Public ports wait until you confirm them, and database access from outside closes.',
	'Previews are removed, and some apps from templates go into maintenance.',
	'Webhook secrets, site sign-ins, Git and registry credentials are those of the backup.'
];

/** Left by the restore page for the signed-out and sign-in screens: the restore ends every session. */
export const RESTORE_SENT = 'sd-restore';
export const RESTORE_HELP = 'sd-restore-help';
/** What is left there when it was a going back, not the time of a backup. */
export const SENT_BACK = 'back';
