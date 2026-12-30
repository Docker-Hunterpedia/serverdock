// State that has to survive a route change within one visit, held in memory only
// (never in storage): the user name between the password and code steps, when the
// pending two-factor step ends, and what the Overview should tell you about this
// sign-in (failed attempts, an unwritten audit record).
import type { Notice } from './api';

export const flow = $state({ username: '', pendingUntil: 0 });
export const flash = $state<{ notice?: Notice; audit?: string }>({});

/** True while recovery codes, or a secret that is shown once, are on screen and not yet marked saved (the nav Sign out asks first). */
export const guard = $state({ unsavedCodes: false, unsavedSecret: false });

/**
 * What the Deploy page shows once after "Create and deploy": which service and deploy
 * number was just created, the warnings (shares_panel_address) and, when the proxy did
 * not apply the route yet (applied false), the server's notice. The page takes it and
 * clears it, so it is never shown twice or for another deploy.
 */
export type Created = {
	service?: string;
	number?: number;
	warnings?: { code: string; message: string }[];
	port?: number | null;
	applied?: boolean;
	notice?: string;
};
export const created = $state<Created>({});

/** Takes what was stored for this deploy (if it is the one just created) and clears it. */
export function takeCreated(service: string, number: number): Created | undefined {
	const mine = created.service === service && created.number === number ? { ...created, warnings: [...(created.warnings ?? [])] } : undefined;
	for (const k of Object.keys(created) as (keyof Created)[]) delete created[k];
	return mine;
}

/**
 * A message for the Services list, set when a page sends the user there (a delete that
 * was queued). The list takes it once and clears it.
 */
export const listNotice = $state<{ message?: string; job?: number; ref?: string }>({});
export function takeListNotice(): { message: string; job?: number; ref?: string } {
	const m = { message: listNotice.message ?? '', job: listNotice.job, ref: listNotice.ref };
	delete listNotice.message;
	delete listNotice.job;
	delete listNotice.ref;
	return m;
}

/** The notice after "New database" (plan 0020 D6): the database page shows it once and clears it. */
export const dbCreated = $state<{ service?: string; notice?: string }>({});
export function takeDbCreated(service: string): string {
	const m = dbCreated.service === service ? (dbCreated.notice ?? '') : '';
	delete dbCreated.service;
	delete dbCreated.notice;
	return m;
}

/** A build that a button of another page queued: the Builds page says it once and opens it. */
export const buildQueued = $state<{ service?: string; build?: number }>({});
export function takeBuildQueued(service: string): number | undefined {
	const n = buildQueued.service === service ? buildQueued.build : undefined;
	delete buildQueued.service;
	delete buildQueued.build;
	return n;
}
