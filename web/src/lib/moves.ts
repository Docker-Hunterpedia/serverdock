// Moving an app to another server (plan 0046 A): the types, the calls and the words. What
// blocks a move, what each tick asks and what stays behind are the server's sentences, shown as
// sent: a key this page does not know is a tick like any other.
import type { components } from './api-types';
import { runAction, withStepUp } from './api';
import { howLong } from './volumes';

type S = components['schemas'];

export type MovePlan = S['MovesPlanOutput'];
export type MoveStarted = S['MovesMoveOutput'];
export type Move = S['MovesGetOutput'];
export type MoveInput = S['MovesPlanInput'];
/** A move as the list has it: less than one move read by itself. */
export type ListedMove = NonNullable<S['MovesListOutput']['moves']>[number];
export type BackPlan = S['MovesBackPlanOutput'];

export const planMove = (input: MoveInput, signal?: AbortSignal) => runAction<MovePlan>('moves.plan', input, signal);
/** `typed`: the <project>/<service> the person typed. */
export const startMove = (input: MoveInput, typed: string) => withStepUp(() => runAction<MoveStarted>('moves.move', input, undefined, typed), `to move ${input.service}`, 'Move');
export const getMove = (move: number, signal?: AbortSignal) => runAction<Move>('moves.get', { move }, signal);
export const listMoves = (signal?: AbortSignal) => runAction<S['MovesListOutput']>('moves.list', {}, signal);
export const cancelMove = (move: number) => runAction<S['MovesCancelOutput']>('moves.cancel', { move });

export const planBack = (service: string, signal?: AbortSignal) => runAction<BackPlan>('moves.back_plan', { service }, signal);
/** `service` is the one the plan named, and what the person typed. */
export const goBack = (input: S['MovesGoBackInput'], typed: string) => withStepUp(() => runAction<S['MovesGoBackOutput']>('moves.go_back', input, undefined, typed), `to give ${input.service} back`, 'Go back');

export const movePath = (move: number) => `/moves/${move}`;
export const serverWord = (server: string) => (server === 'local' ? 'this server' : server);

/** Still being worked on: it can be cancelled, and the page reads it again. */
export const isOpen = (state: Move['state']) => state === 'preparing' || state === 'running' || state === 'returning';

/** Where it stands, in one heading word and one sentence that claims no more than the state says. */
export function stateWords(m: Pick<Move, 'state' | 'from_server' | 'to_server' | 'stopped_at'>): { word: string; text: string } {
	const from = serverWord(m.from_server);
	const to = serverWord(m.to_server);
	switch (m.state) {
		case 'preparing':
			return { word: 'Getting ready', text: `The app still runs on ${from}. Nothing was stopped.` };
		case 'running':
			return m.stopped_at
				? { word: 'Moving: the app is down', text: `The app was stopped on ${from} and is being brought up on ${to}.` }
				: { word: 'Moving', text: `The app still runs on ${from} while ${to} gets it ready.` };
		case 'switched':
			return { word: 'Moved', text: `The app was switched to ${to}. ${from} keeps its data, variables and files.` };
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
