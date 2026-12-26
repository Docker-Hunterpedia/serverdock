// Moving an app to another server (plan 0046 A): the types, the calls and the words. What
// blocks a move, what each tick asks and what stays behind are the server's sentences, shown as
// sent: a key this page does not know is a tick like any other.
import type { components } from './api-types';
import { runAction, withStepUp } from './api';
import { howLong } from './volumes';

type S = components['schemas'];

/** One domain in a plan: the server's words for its certificate and its DNS record. */
export type MoveDomain = { name: string; certificate: string; record: string };
/** Written out until the generated types have them (w3/0046-a6). */
type Names = { domains?: MoveDomain[]; covered_names?: string[] };
/** Written out until the generated types have them (w3/0046-a2). */
export type Secrets = 'copy' | 'names';
export type MovePlan = S['MovesPlanOutput'] & Names & { can_copy?: boolean; goes?: string[] };
export type MoveStarted = S['MovesMoveOutput'];
/** waiting_names: the domains whose DNS has not been seen at the server the app went to. */
export type Move = S['MovesGetOutput'] & { waiting_names?: string[] };
export type MoveInput = S['MovesPlanInput'] & { accept_names?: string[]; mode?: 'move' | 'copy'; secrets?: Secrets };
/** moves.copy has no mode: it is one. */
export type CopyInput = Omit<MoveInput, 'mode' | 'max_down_min' | 'keep_name' | 'accept_names'>;
export type BackInput = S['MovesGoBackInput'] & { accept_names?: string[] };
/** A move as the list has it: less than one move read by itself. */
export type ListedMove = NonNullable<S['MovesListOutput']['moves']>[number];
export type BackPlan = S['MovesBackPlanOutput'] & Names;

export const planMove = (input: MoveInput, signal?: AbortSignal) => runAction<MovePlan>('moves.plan', input, signal);
/** `typed`: the <project>/<service> the person typed. */
export const startMove = (input: MoveInput, typed: string) => withStepUp(() => runAction<MoveStarted>('moves.move', input, undefined, typed), `to move ${input.service}`, 'Move');
// The name is not in the generated types yet (w3/0046-a2).
export const startCopy = (input: CopyInput) => withStepUp(() => runAction<MoveStarted>('moves.copy' as 'settings.summary', input), `to copy ${input.service}`, 'Copy');
export const getMove = (move: number, signal?: AbortSignal) => runAction<Move>('moves.get', { move }, signal);
export const listMoves = (signal?: AbortSignal) => runAction<S['MovesListOutput']>('moves.list', {}, signal);
export const cancelMove = (move: number) => runAction<S['MovesCancelOutput']>('moves.cancel', { move });

export const planBack = (service: string, signal?: AbortSignal) => runAction<BackPlan>('moves.back_plan', { service }, signal);
/** `service` is the one the plan named, and what the person typed. */
export const goBack = (input: BackInput, typed: string) => withStepUp(() => runAction<S['MovesGoBackOutput']>('moves.go_back', input, undefined, typed), `to give ${input.service} back`, 'Go back');

/** The tick for the covered names; no key of the server has this form. */
export const COVERED = 'covered names';
/** The list runs both ways: what the target's check covers, and checks of others over these domains. */
export const coveredText = (names: string[], what: 'move' | 'way back') =>
	`A DNS check lets a server get certificates for every name below the checked one. After this ${what} that reaches between the app's domains and these names on other servers: ${names.join(', ')}. A server keeps such a certificate even if the ${what} fails.`;

export const movePath = (move: number) => `/moves/${move}`;
export const serverWord = (server: string) => (server === 'local' ? 'this server' : server);

/** Still being worked on: it can be cancelled, and the page reads it again. */
export const isOpen = (state: Move['state']) => state === 'preparing' || state === 'running' || state === 'returning';

/** Where it stands, in one heading word and one sentence that claims no more than the state says. */
export function stateWords(m: Pick<Move, 'state' | 'from_server' | 'to_server' | 'stopped_at' | 'reason_code'> & { mode?: string }): { word: string; text: string } {
	const from = serverWord(m.from_server);
	const to = serverWord(m.to_server);
	// A restore brought back older records: where the app runs now is not recorded in them.
	if (m.reason_code === 'restored') {
		if (m.mode === 'copy') return { word: 'Not known', text: `ServerDock was restored while this copy was under way. Whether there is a copy on ${to} is not known: check there.` };
		const where = m.state === 'failed' ? `The app may run on ${to} with newer data: check there first.` : `The app may run on ${to} or on ${from}: check both first.`;
		return { word: 'Not known', text: `ServerDock was restored while this move was under way. ${where}` };
	}
	if (m.mode === 'copy') {
		switch (m.state) {
			case 'preparing':
				return { word: 'Getting ready', text: `The original keeps running on ${from}.` };
			case 'running':
				return { word: 'Copying', text: `The original keeps running on ${from} while ${to} gets a copy.` };
			case 'done':
				return { word: 'Copied', text: `A copy was made on ${to}. The original on ${from} was not stopped or changed.` };
			case 'failed':
				return { word: 'Not copied', text: `The copy ended without finishing. The original on ${from} was not stopped or changed.` };
		}
	}
	switch (m.state) {
		case 'preparing':
			return { word: 'Getting ready', text: `The app still runs on ${from}. Nothing was stopped.` };
		case 'running':
			return m.stopped_at
				? { word: 'Moving: the app is down', text: `The app was stopped on ${from} and is being brought up on ${to}.` }
				: { word: 'Moving', text: `The app still runs on ${from} while ${to} gets it ready.` };
		case 'switched':
			return { word: 'Moved', text: `The app was switched to ${to}. ${from.charAt(0).toUpperCase() + from.slice(1)} keeps its data, variables and files.` };
		case 'done':
			return { word: 'Moved', text: `The app was switched to ${to}.` };
		case 'returning':
			return { word: 'Going back', text: `The app is being brought up on ${from} again.` };
		case 'returned':
			return { word: 'Gone back', text: `The app was switched back to ${from}.` };
		case 'failed':
			return { word: 'Not moved', text: `The move ended without switching the app to ${to}.` };
		default:
			return { word: 'Unknown', text: '' };
	}
}

/** How long the app was down; empty while that is not known. */
export function downFor(m: Pick<Move, 'stopped_at' | 'up_at'>): string {
	if (!m.stopped_at || !m.up_at) return '';
	const ms = Date.parse(m.up_at) - Date.parse(m.stopped_at);
	return ms >= 0 ? howLong(ms) : '';
}
