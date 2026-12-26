// The promote flow (plan 0038 F, plan 0039 D), shared by the service's Promote card and the Environments page:
// name what the target lacks, confirm, and ask once more only when the server says it may be another program.
import type ConfirmDialog from './ConfirmDialog.svelte';
import { ApiError, changedSince, runAction, withStepUp } from './api';
import { promotionLines } from './configfile';
import type { components } from './api-types';
import { missingLines, withoutApiHint } from './environments';
import { hasShape, shapeWords } from './processes';
import { actionMessage, getService } from './services';

export type Promoted = components['schemas']['ServicesPromoteOutput'];
type Diff = components['schemas']['EnvironmentsDiffOutput'];

export type PromoteFlow = {
	dialog: ConfirmDialog;
	/** <project>/<service> */
	from: string;
	to: string;
	/** What the source runs now, for the confirmation. */
	image: string;
	number: number;
	/** Reads the source again after another version went live there; undefined when it cannot be shown. */
	reread(): Promise<{ image: string; number: number } | undefined>;
	/** The target's project is the production of the source's: the dialog says "production". */
	toProduction: boolean;
	/** False once the page shows something else: nothing more is asked or sent. */
	here(): boolean;
	/** Takes the page's action lock and says the label; null when another action runs. */
	begin(label: string): (() => void) | null;
	done(r: Promoted): void;
	cancelled(): void;
	fail(e: unknown): Promise<void>;
};

/** The names the target lacks. A failed comparison is said, never taken for "nothing is missing". */
async function missing(f: PromoteFlow): Promise<string[]> {
	const [fromProject, fromService] = f.from.split('/');
	const [toProject, toService] = f.to.split('/');
	// environments.diff compares services of the same name.
	if (fromService !== toService) return [];
	const target = f.toProduction ? 'production' : toProject;
	try {
		return missingLines(await runAction<Diff>('environments.diff', { from: fromProject, to: toProject }), toService, target);
	} catch (e) {
		if (e instanceof ApiError && e.status === 401) throw e;
		return [`ServerDock could not compare the variable and file names of the two${e instanceof ApiError ? ` (${e.message})` : ''}. Check them yourself before you go on.`];
	}
}

/** `note` says why the question is asked again. */
export async function promoteFlow(f: PromoteFlow, note?: string): Promise<void> {
	// No message: it would still stand behind the dialog, saying a comparison is running.
	const lock = f.begin('');
	if (!lock) return;
	let warnings: string[];
	try {
		warnings = await missing(f);
	} catch (e) {
		if (f.here()) await f.fail(e);
		return;
	} finally {
		lock();
	}
	if (!f.here()) return;
	// The target keeps its own copies and workers (plan 0043): a difference is said before, not found after.
	const shapes = await differentShapes(f.from, f.to);
	if (!f.here()) return;
	const file = await promotionLines(f.from, f.to, f.number);
	if (!f.here()) return;
	warnings = [...warnings, ...shapes, ...file];
	const lines = [
		...(note ? [note] : []),
		`${f.to} deploys the image that ${f.from} runs now: ${f.image} (deploy #${f.number}). Nothing is built or pulled again.`,
		'It keeps its own variables, files, limits, volumes and domains. Its health check decides whether the new version takes over.'
	];
	if (!(await f.dialog.ask({ title: `Promote to ${f.to}?`, lines, warnings, confirm: 'Promote' }))) {
		// Back closes the dialog too: nothing is said on another page.
		if (f.here()) f.cancelled();
		return;
	}
	if (!f.here()) return;
	const other = await send(f, false);
	if (other === null) return again(f);
	if (other === undefined || !f.here()) return;
	const ok = await f.dialog.ask({
		title: `Replace the program of ${f.to}?`,
		// The server's reason, not a guess from the image names.
		lines: [other],
		warnings: [`${f.to} may run a different program with its own data and variables. If automatic updates are on for it, they are turned off.`],
		confirm: 'Replace and deploy',
		danger: true
	});
	if (!f.here()) return;
	if (!ok) f.cancelled();
	else if ((await send(f, true)) === null) await again(f);
}

let stale = '';

/** Another version went live than the one confirmed: nothing was promoted, so the new one is read and asked about. */
async function again(f: PromoteFlow): Promise<void> {
	const why = stale;
	const now = f.here() ? await f.reread() : undefined;
	if (now && f.here()) await promoteFlow({ ...f, ...now }, why);
}

async function differentShapes(from: string, to: string): Promise<string[]> {
	try {
		const [a, b] = await Promise.all([getService(from), getService(to)]);
		if ((!hasShape(a) && !hasShape(b)) || shapeWords(a) === shapeWords(b)) return [];
		return [`${to} keeps its own copies and workers (${shapeWords(b)}), which differ from those of ${from} (${shapeWords(a)}). They are not copied over.`];
	} catch {
		return [`ServerDock could not compare the copies and workers of ${from} and ${to}. Check them yourself before you go on.`];
	}
}

/** Returns the server's reason when it asks to confirm that the program may be another one, and null when the live version is not the one confirmed. */
async function send(f: PromoteFlow, ack: boolean): Promise<string | null | undefined> {
	const end = f.begin('Promote request sent, waiting for the answer…');
	if (!end) return;
	try {
		const r = await withStepUp(() => runAction<Promoted>('services.promote', { from: f.from, to: f.to, deploy: f.number, ack_other_image: ack }), `to promote to ${f.to}`, 'Promote');
		if (f.here()) f.done(r);
	} catch (e) {
		if (!f.here()) return;
		if (!ack && e instanceof ApiError && e.code === 'other_image') {
			const s = actionMessage(withoutApiHint(e.message));
			return s.charAt(0).toUpperCase() + s.slice(1);
		}
		await f.fail(e);
		if ((stale = changedSince(e))) return null;
	} finally {
		end();
	}
}
