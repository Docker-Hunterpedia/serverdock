// The questions of the deploy lock (plan 0074), asked in the page's own dialogs. Each gives the sentence that says what
// happened, or undefined when nothing was done. A failure that is not of what was typed is thrown.
import type ConfirmDialog from './ConfirmDialog.svelte';
import type FormDialog from './FormDialog.svelte';
import { ApiError, runAction } from './api';
import { REASON_HINT, liftLines, lockResult } from './lock';
import { deployPath, mutationMessage, type Service } from './services';
import { docUrl } from './site';

export async function askLock(form: FormDialog | undefined, s: Service): Promise<string | undefined> {
	const running = s.last_deploy?.status === 'running' ? s.last_deploy.number : 0;
	let said = '';
	let fault: unknown;
	const asked = await form?.ask(
		{
			title: `Lock deploys of ${s.service}?`,
			lines: ['Until the lock is lifted, new versions are refused, queued ones are cancelled and a running deploy finishes.'],
			...(running ? { link: { href: deployPath(s.project, s.name, running), text: `Open running deploy #${running} to cancel it` } } : {}),
			label: 'Reason',
			value: '',
			hint: REASON_HINT,
			invalid: 'Enter a reason.',
			confirm: 'Lock deploys',
			guide: { href: docUrl('guides/deploy-lock/'), about: 'the deploy lock' }
		},
		async (reason) => {
			try {
				said = lockResult(s.service, await runAction('services.lock_deploys', { service: s.service, reason }));
			} catch (e) {
				// A refusal stays in the dialog with what was typed; a sign-in that ended is the page's to say.
				if (e instanceof ApiError && e.status !== 401) return mutationMessage(e);
				fault = e;
			}
		}
	);
	if (!asked?.ok) return;
	if (fault) throw fault;
	return said;
}

export async function askLift(question: ConfirmDialog | undefined, s: Service): Promise<string | undefined> {
	if (!(await question?.ask({ title: `Lift the lock of ${s.service}?`, lines: liftLines(s), confirm: 'Lift the lock' }))) return;
	await runAction('services.unlock_deploys', { service: s.service });
	return 'The lock is lifted. Nothing was deployed.';
}
