<script lang="ts">
	// The question before a Stop, and the Stop and Start requests (plan 0052). A page draws it once and calls stop()
	// or start() from its buttons and menus (power.ts). Both are queued work: nothing here says it is done.
	import ConfirmDialog from './ConfirmDialog.svelte';
	import { runAction } from './api';
	import { stopLines, type PowerService } from './power';

	type Props = {
		/** The request was accepted: what to say. The page reads the service again. */
		queued: (message: string, service: string) => void | Promise<void>;
		failed: (e: unknown) => void | Promise<void>;
		/** Runs as a request is sent; returns what ends it, or null to not send it now. */
		begin: (label: string) => (() => void) | null;
		/** Says what is going on before the question is there. */
		say: (message: string) => void;
	};
	let { queued, failed, begin, say }: Props = $props();
	let dialog: ConfirmDialog | undefined = $state();
	let asking = false;
	/** Counts close(): a question for a page that was left is not opened. */
	let closed = 0;

	export async function stop(s: PowerService) {
		if (asking) return;
		asking = true;
		const at = closed;
		let ok: boolean | undefined;
		try {
			const [project, name] = s.service.split('/');
			say(`Checking which services use ${s.service}…`);
			const users = await runAction<{ links: { from: string; to: string }[]; unread: string[] }>('projects.links', { project }, AbortSignal.timeout(8000)).then(
				(out) => (out.unread.length ? undefined : out.links.filter((l) => l.to === name && l.from !== name).map((l) => l.from)),
				() => undefined
			);
			if (at !== closed) return;
			say('');
			ok = await dialog?.ask({ title: `Stop ${s.service}?`, lines: stopLines(s, users), confirm: 'Stop', danger: true });
		} finally {
			asking = false;
		}
		if (ok) await send('services.stop', s.service, `Sending the Stop request for ${s.service}…`, () => `Stop queued for ${s.service}. The app runs until its containers have stopped.`);
	}

	export async function start(s: PowerService) {
		await send('services.start', s.service, `Sending the Start request for ${s.service}…`, (out) =>
			out.deploy ? `The containers of ${s.service} were gone, so deploy #${out.deploy} was queued.` : `Start queued for ${s.service}. It is running once its health check passes.`
		);
	}

	/** Closes the question (the page moved on). */
	export function close() {
		closed++;
		dialog?.close();
	}

	async function send(action: 'services.stop' | 'services.start', service: string, label: string, said: (out: { deploy?: number }) => string) {
		const end = begin(label);
		if (!end) return;
		try {
			const out = await runAction<{ deploy?: number }>(action, { service });
			await queued(said(out), service);
		} catch (e) {
			await failed(e);
		} finally {
			end();
		}
	}
</script>

<ConfirmDialog bind:this={dialog} />
