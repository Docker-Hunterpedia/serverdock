// The deploy lock of a service (plan 0074): the words of its banner, its questions and what a lock did. LockDialog.svelte
// asks and runs the two actions. Free of the app's imports, so node can test it (scripts/lock.test.mjs).

export type Lock = { at?: string; by?: string; by_admin?: boolean; reason?: string };

/** Said to a member where an administrator's lock is to be lifted. */
export const ADMIN_LOCKED = 'An administrator locked this service; ask one to lift it.';
/** Said where a deploy is asked for while the service is locked. */
export const LOCKED_REFUSAL = 'This service is locked. The lock has to be lifted first.';
/** Under the field of the reason. */
export const REASON_HINT = 'Everybody who can see this app reads this, and so do AI clients you connected. No passwords.';
/** What the question of an administrator's rollback adds. */
export const ROLLBACK_LOCKED = 'This service is locked. Your rollback goes live, and the lock stays on.';

/** "23 December", in UTC as every time of the panel. */
export function day(iso: string | undefined): string {
	const d = new Date(iso ?? '');
	return Number.isNaN(d.getTime()) ? '' : d.toLocaleDateString('en-GB', { day: 'numeric', month: 'long', timeZone: 'UTC' });
}

/** The banner after its first word, "Locked". The reason is somebody's text: it is shown as text only. */
export function lockedSentence(l: Lock): string {
	const since = day(l.at);
	return `${since ? ` since ${since}` : ''}${l.by ? ` by ${l.by}` : ''}: '${l.reason ?? ''}'. New versions are refused. Restart, Stop and Start work.`;
}


type Locked = { cancelled_deploys?: number[] | null; cancelled_builds?: number[] | null; running_deploy?: number; running_build?: number };

/** What a lock did: what it cancelled and what still runs (plan 0074, D4). */
export function lockResult(service: string, out: Locked): string {
	const gone = [...(out.cancelled_deploys ?? []).map((n) => `deploy #${n}`), ...(out.cancelled_builds ?? []).map((n) => `build #${n}`)];
	return (
		`${service} is locked.` +
		(gone.length ? ` Cancelled: ${gone.join(', ')}.` : '') +
		(out.running_deploy ? ` Deploy #${out.running_deploy} still runs and finishes.` : '') +
		(out.running_build ? ` Build #${out.running_build} still runs, and is not deployed.` : '')
	);
}

type Refused = { at: string; commit?: string; reason?: string };
type Liftable = { refused_push?: Refused | null; auto_update?: { enabled?: boolean; paused?: boolean } | null };

/** The question before a lock is lifted. */
export function liftLines(s: Liftable): string[] {
	const out = ['Nothing is deployed now. New versions can go live again.'];
	const push = s.refused_push;
	if (push?.reason === 'locked') out.push(`The push${push.commit ? ` of ${push.commit.slice(0, 7)}` : ''} was not deployed; use Deploy for the newest commit.`);
	if (s.auto_update?.enabled && !s.auto_update.paused) out.push('Automatic updates go on in their next window.');
	return out;
}
