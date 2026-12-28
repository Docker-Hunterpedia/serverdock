<script lang="ts">
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import { openMenu } from '../../../../../lib/preview/project/pop.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import { say, shop } from '../../../../../lib/preview/project/state.svelte';

	let name = $state(shop.name);
	let description = $state(shop.description);
	function save(e: SubmitEvent) {
		e.preventDefault();
		shop.description = description.trim();
		say(name.trim() === shop.name ? 'Saved.' : 'Saved. The preview keeps the name shop.');
		name = shop.name;
	}

	let dialog: Dialog | undefined = $state();
	let renaming = $state('');
	let env = $state('');
	let error = $state('');
	function ask(from = '') {
		renaming = from;
		env = from;
		error = '';
		dialog?.open();
	}
	function saveEnv(e: SubmitEvent) {
		e.preventDefault();
		const n = env.trim();
		if (!/^[a-z][a-z0-9-]{0,29}$/.test(n)) return void (error = 'Use lower case letters, digits and dashes, starting with a letter.');
		if (n !== renaming && shop.environments[n]) return void (error = `There is already an environment called ${n}.`);
		if (renaming && n !== renaming) {
			shop.environments = Object.fromEntries(Object.entries(shop.environments).map(([k, v]) => [k === renaming ? n : k, v]));
			if (shop.env === renaming) shop.env = n;
			if (shop.defaultEnv === renaming) shop.defaultEnv = n;
		} else if (!renaming) shop.environments[n] = [];
		dialog?.close();
		say(renaming ? 'Environment renamed.' : `Environment ${n} created. It has no services yet.`);
	}
	function envMenu(n: string, button: HTMLElement) {
		openMenu(
			`Actions for ${n}`,
			[
				{ label: 'Open', icon: 'open', onpick: () => { shop.env = n; say(`Showing ${n}.`); } },
				{ label: 'Make default', icon: 'check', onpick: () => { shop.defaultEnv = n; say(`${n} is the default.`); } },
				{ label: 'Rename', icon: 'edit', onpick: () => ask(n) },
				'separator',
				{ label: 'Delete', icon: 'trash', danger: true, onpick: () => {
					if (n === shop.defaultEnv) return say(`${n} is the default. Make another one the default first.`);
					if (shop.environments[n].length) return say(`${n} still has services. Delete them first.`);
					delete shop.environments[n];
					if (shop.env === n) shop.env = shop.defaultEnv;
					say(`${n} is deleted.`);
				} }
			],
			button
		);
	}
	const total = $derived(Object.values(shop.environments).reduce((n, v) => n + v.length, 0));
	onMount(() => {
		if (page.url.hash === '#environments') ask();
	});
</script>

<svelte:head><title>Settings · {shop.name} · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Project settings</PageHeading>
		<p class="sub">Name, environments and deleting the project.</p>
	</div>
</div>

<div class="page-col">
	<div class="stack">
		<Card id="general" title="General">
			<form onsubmit={save}>
				<Field id="p-name" label="Name" bind:value={name} hint="Part of the address other projects use." />
				<Field id="p-desc" label="Description" bind:value={description} />
				<button type="submit" class="primary">Save changes</button>
			</form>
		</Card>
	</div>
	<div class="stack" id="environments">
		<Card id="envs" title="Environments">
			{#snippet actions()}<button type="button" onclick={() => ask()}><PIcon name="plus" /> New environment</button>{/snippet}
			<ul class="envs" role="list">
				{#each Object.entries(shop.environments) as [n, list] (n)}
					<li>
						<span class="n"><b>{n}</b>{#if n === shop.defaultEnv}<Badge symbol="✓" word="Default" />{/if}</span>
						<span class="c">{list.length} {list.length === 1 ? 'service' : 'services'}</span>
						<button type="button" class="dots" aria-haspopup="menu" onclick={(e) => envMenu(n, e.currentTarget)}><PIcon name="more" /><span class="sr">Actions for {n}</span></button>
					</li>
				{/each}
			</ul>
		</Card>
	</div>
	<section class="danger" aria-labelledby="del-title">
		<h2 id="del-title">Delete project</h2>
		<div class="textrow">
			<p class="note" id="del-why">{total ? `Closed while the project has services. It has ${total}. Delete them first.` : 'This removes the project and its variables. It cannot be undone.'}</p>
			<button type="button" class="danger-confirm" aria-disabled={total ? 'true' : undefined} aria-describedby="del-why" onclick={() => !total && say('The preview keeps the project.')}>Delete project</button>
		</div>
	</section>
</div>

<Dialog bind:this={dialog} title={renaming ? `Rename ${renaming}` : 'New environment'}>
	<form onsubmit={saveEnv} novalidate>
		<Field id="e-name" label="Name" bind:value={env} {error} hint="For example staging or test." />
		<div class="actions"><button type="button" onclick={() => dialog?.close()}>Cancel</button><button type="submit" class="primary">{renaming ? 'Rename' : 'Create environment'}</button></div>
	</form>
</Dialog>

<style>
	.page-col {
		max-width: 48rem;
	}
	.stack :global(.panel-actions button) {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
	}
	.envs {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.envs li {
		display: flex;
		align-items: center;
		gap: 1rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.envs li:last-child {
		border-bottom: 0;
	}
	.n {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		flex: 1;
	}
	.c {
		color: var(--faint);
		white-space: nowrap;
	}
	.dots {
		display: grid;
		place-items: center;
		width: var(--target);
		padding: 0;
	}
	.danger {
		padding: 1rem 1.25rem;
		border: 1px solid var(--red);
		border-radius: 0.75rem;
	}
	.danger h2 {
		font-size: 0.9375rem;
	}
	.danger .note {
		margin: 0;
		flex: 1 1 18rem;
	}
	.actions {
		justify-content: flex-end;
	}
</style>
