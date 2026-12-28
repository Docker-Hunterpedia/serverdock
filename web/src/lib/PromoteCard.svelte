<script lang="ts">
	// Promote (plan 0038, track F): deploy the exact image this service runs now on another one, with that one's own settings.
	import { onDestroy, onMount, tick } from 'svelte';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import { isPreview } from './environments';
	import { isAdmin, usesServerFolder } from './me.svelte';
	import { promoteFlow } from './promote';
	import { useService } from './servicectx.svelte';
	import { deployPath, listServices, type Service } from './services';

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
			const all = await listServices(ctrl.signal);
			// In an environment, the production service of the same name is chosen already.
			const mine = all.find((s) => s.service === ctx.ref);
			const production = mine?.environment_of ? `${mine.environment_of}/${mine.name}` : '';
			others = all;
			await tick();
			if (targets.some((s) => s.service === production)) to = production;
		} catch {
			failed = !ctrl.signal.aborted;
		}
	});
	onDestroy(() => {
		ctrl.abort();
		dialog?.close();
	});

	const me = $derived(others?.find((s) => s.service === ctx.ref));
	const able = $derived((others ?? []).filter((s) => s.service !== ctx.ref && !s.database && !isPreview(s.environment ?? '') && (s.server || 'local') === (me?.server || 'local')));
	// A new image beside a folder of the server needs an administrator: a member is not offered those.
	const targets = $derived(able.filter((s) => isAdmin() || !usesServerFolder(s)));

	async function promote(e: SubmitEvent) {
		e.preventDefault();
		const live = ctx.live;
		const target = targets.find((s) => s.service === to);
		if (!live || !dialog || !ctx.idle()) return;
		missing = !target;
		if (!target) {
			await tick(); // the error is there to be read with the field
			return document.getElementById('promote-to')?.focus();
		}
		const from = ctx.ref;
		result = undefined;
		await promoteFlow({
			dialog,
			from,
			to: target.service,
			image: live.image_ref ?? '',
			number: live.number,
			reread: async () => {
				await ctx.load(false);
				return ctx.live && { image: ctx.live.image_ref ?? '', number: ctx.live.number };
			},
			toProduction: me?.environment_of === target.project,
			here: () => ctx.ref === from,
			begin: (label) => ctx.begin(label),
			done: (r) => {
				result = { to: r.service, deploy: r.deploy, notice: r.notice ?? '' };
				ctx.say(`Deploy #${r.deploy} of ${r.service} is queued. It is not live yet.`);
			},
			cancelled: () => ctx.say('Cancelled. Nothing was promoted.'),
			fail: (e) => ctx.fail(e)
		});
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
			<p class="note">{able.length ? 'Promoting to an app that uses a folder of the server needs an administrator.' : 'There is no other service on this server that can take it.'}</p>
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
			{#if targets.length < able.length}<p class="hint">Apps that use a folder of the server are not listed: promoting to them needs an administrator.</p>{/if}
			{#if result}
				{const [p, n] = $derived(result.to.split('/'))}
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
	}
	.field {
		margin: 0;
		min-width: min(100%, 16rem);
	}
</style>
