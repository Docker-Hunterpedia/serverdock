<script lang="ts">
	// Promote (plan 0038, track F): deploy the exact image this service runs now on another one, with that one's own settings.
	import { onDestroy, onMount, tick } from 'svelte';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import { ApiError, runAction, withStepUp } from './api';
	import type { components } from './api-types';
	import { useService } from './servicectx.svelte';
	import { deployPath, listServices, type Service } from './services';

	type Promoted = components['schemas']['ServicesPromoteOutput'];
	const ctx = useService();
	let dialog: ConfirmDialog | undefined = $state();
	let others: Service[] | undefined = $state();
	let failed = $state(false);
	let to = $state('');
	let missing = $state(false);
	let result: { to: string; deploy: number; notice: string } | undefined = $state();
	const ctrl = new AbortController();

	onMount(async () => {
		try {
			others = await listServices(ctrl.signal);
		} catch {
			failed = !ctrl.signal.aborted;
		}
	});
	onDestroy(() => {
		ctrl.abort();
		dialog?.close();
	});

	const me = $derived(others?.find((s) => s.service === ctx.ref));
	const targets = $derived((others ?? []).filter((s) => s.service !== ctx.ref && !s.database && (s.server || 'local') === (me?.server || 'local')));

	async function promote(e: SubmitEvent) {
		e.preventDefault();
		const live = ctx.live;
		const target = targets.find((s) => s.service === to);
		if (!live || !ctx.idle()) return;
		missing = !target;
		if (!target) {
			await tick(); // the error is there to be read with the field
			return document.getElementById('promote-to')?.focus();
		}
		const from = ctx.ref;
		const lines = [`${target.service} deploys the image that ${from} runs now: ${live.image_ref} (deploy #${live.number}). Nothing is built or pulled again.`, `It keeps its own variables, files, limits, volumes and domains. Its health check decides whether the new version takes over.`];
		if (!(await dialog?.ask({ title: `Promote to ${target.service}?`, lines, confirm: 'Promote' })) || ctx.ref !== from) return;
		if (await send(from, target, false)) return;
		const other = await dialog?.ask({
			title: `Replace the program of ${target.service}?`,
			lines: [`${target.service} is set to run ${target.image_ref || 'another image'}. ${from} runs ${live.image_ref}, which is another image.`],
			warnings: [`${target.service} will run a different program with its own data and variables. If automatic updates are on for it, they are turned off.`],
			confirm: 'Replace and deploy',
			danger: true
		});
		if (ctx.ref !== from) return;
		if (other) await send(from, target, true);
		else ctx.say('Cancelled. Nothing was promoted.');
	}

	/** Returns false when the server asks to confirm that the image is another one. */
	async function send(from: string, target: Service, ack: boolean): Promise<boolean> {
		const end = ctx.begin('Promote request sent, waiting for the answer…');
		if (!end) return true;
		result = undefined;
		try {
			const r = await withStepUp(() => runAction<Promoted>('services.promote', { from, to: target.service, ack_other_image: ack }), `to promote to ${target.service}`, 'Promote');
			if (ctx.ref !== from) return true;
			result = { to: r.service, deploy: r.deploy, notice: r.notice };
			ctx.say(`Deploy #${r.deploy} of ${r.service} is queued. It is not live yet.`);
		} catch (e) {
			if (ctx.ref !== from) return true;
			if (!ack && e instanceof ApiError && e.code === 'other_image') return false;
			await ctx.fail(e);
		} finally {
			end();
		}
		return true;
	}
</script>

<ConfirmDialog bind:this={dialog} />

{#if ctx.live && !me?.database}
	<Card id="promote" title="Promote this version">
		<p class="note">Run the image that is live here on another service, for example from staging to production. The other service keeps its own variables, files and domains.</p>
		{#if failed}
			<p class="note">The other services could not be loaded. Reload the page to try again.</p>
		{:else if !others}
			<p class="note">Loading the services…</p>
		{:else if targets.length === 0}
			<p class="note">There is no other service on this server that can take it.</p>
		{:else}
			<form novalidate onsubmit={promote} class="form">
				<div class="field">
					<label for="promote-to">Promote to</label>
					<select id="promote-to" bind:value={to} onchange={() => (missing = false)} aria-invalid={missing ? 'true' : undefined} aria-describedby={missing ? 'promote-to-error' : undefined}>
						<option value="">Choose a service</option>
						{#each targets as s (s.service)}<option value={s.service}>{s.service}</option>{/each}
					</select>
					{#if missing}<p id="promote-to-error" class="error">Choose the service that gets this version.</p>{/if}
				</div>
				<button type="submit" aria-disabled={ctx.busy ? 'true' : undefined}>Promote…</button>
			</form>
			{#if result}
				{@const [p, n] = result.to.split('/')}
				<p class="note" data-testid="promoted"><a href={deployPath(p, n, result.deploy)}>Follow deploy #{result.deploy} of {result.to}</a>{#if result.notice}. {result.notice}{/if}</p>
			{/if}
		{/if}
	</Card>
{/if}

<style>
	.form {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		align-items: end;
		padding: 0 1.25rem 1.25rem;
	}
	.field {
		margin: 0;
		min-width: min(100%, 16rem);
	}
</style>
