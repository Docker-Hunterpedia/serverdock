// What the look after a start found about an app's branch (plan 0066), in words.
import type { components } from './api-types';
import { absolute } from './time';

export type PushCheck = NonNullable<components['schemas']['ServicesGetOutput']['push_check']>;

const WHY: Record<string, string> = {
	no_answer: 'no answer',
	busy: 'it is limiting requests',
	refused: 'the token was refused',
	not_found: 'the repository was not found',
	bad_answer: 'the answer could not be read',
	not_reached: 'not reached this time'
};

export const problemSentence = (c: PushCheck) =>
	c.problem === 'no_branch'
		? `There is no branch ${c.branch} at ${c.host} any more.`
		: `ServerDock could not ask ${c.host} about new commits (${WHY[c.problem ?? ''] ?? 'no answer'}).`;

export const warningSentence = (c: PushCheck) =>
	c.warning === 'moved'
		? 'The repository has moved. Check the source on the Builds tab before you deploy.'
		: 'The repository at this address is not the one that pushed before. Its name may belong to somebody else now. Check the source on the Builds tab before you deploy.';

export const identitySentence = (c: PushCheck) =>
	`ServerDock could not check that this is still the same repository: ${c.identity === 'hidden_id' ? 'your Git host did not say' : 'it learns that with the next push'}. Look at the commit at your Git host first.`;

/** The lines the question before a deploy of a Git app adds, from what was last found. */
export function deployLines(c: PushCheck): string[] {
	const lines: string[] = [];
	if (c.commit) {
		lines.push(`This builds the newest commit of ${c.branch}: ${c.commit.slice(0, 7)}, or a newer one if there is one.`);
		const running = c.running?.slice(0, 7);
		if (c.rolled_back) lines.push(`The version that runs now was rolled back to${running ? `: commit ${running}` : ''}. Deploying replaces it.`);
		else if (c.not_from_branch) lines.push('The version that runs was not built from this branch. Deploying replaces it.');
		else lines.push(running ? `Running now: commit ${running}.` : 'What runs now is not known.');
	}
	const doubt = c.warning ? warningSentence(c) : c.identity ? identitySentence(c) : '';
	const at = c.warning ? c.warning_at : c.checked_at;
	if (doubt) lines.push(`${doubt}${at ? ` Checked ${absolute(at)}.` : ''}`);
	return lines;
}
