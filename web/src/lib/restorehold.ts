// The hold after a state restore (plan 0046): the words and the call. An app that was not running
// when ServerDock was restored may have been moved since, so nothing of it starts by itself until
// a person confirms it or deploys it by hand.
import { runAction, withStepUp } from './api';

/** The server's own bound on one services.confirm_restored. */
export const MAX_CONFIRM = 200;

export const confirmRestored = (refs: string[]) =>
	withStepUp(() => runAction<{ confirmed: string[] }>('services.confirm_restored', { services: refs }), 'to let held apps run again', 'Confirm');

/** What is said after the answer. The start is queued, so nothing is claimed about running. */
export function confirmedText(confirmed: string[]): string {
	if (confirmed.length === 0) return 'Nothing was held any more: nothing changed.';
	const what = confirmed.length === 1 ? confirmed[0] : `${confirmed.length} apps`;
	return `Confirmed ${what}. What was stopped is started in the background: use Refresh to see whether it runs.`;
}
