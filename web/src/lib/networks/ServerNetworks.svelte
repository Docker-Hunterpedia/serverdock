<script lang="ts">
	// The networks ServerDock made on one server (plan 0053), above Docker's own list. Shared networks are made and
	// removed here; a project's own are changed on its Networks page.
	import { onDestroy, onMount, tick } from 'svelte';
	import { actionCall, runAction, withStepUp, type ActionCall } from '../api';
	import Alerts from '../Alerts.svelte';
	import Card from '../Card.svelte';
	import ConfirmDialog from '../ConfirmDialog.svelte';
	import FormDialog from '../FormDialog.svelte';
	import GuideLink from '../GuideLink.svelte';
	import { docUrl } from '../site';
	import { loadErrorMessage } from '../services';
	import { change, list, saved, type DockerNetworks } from './networks';

	let { server = '' }: { server?: string } = $props();
	let data: DockerNetworks | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let busy = false;
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let form: FormDialog | undefined = $state();
	const ctrl = new AbortController();
	const on = () => (server ? { server } : {});

	async function load() {
		try {
			data = await runAction<DockerNetworks>('docker.networks', on(), ctrl.signal);
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) error = msg;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl.abort());

	async function run(call: (confirm?: string[]) => ActionCall, title: string, button: string) {
		if (busy) return;
		busy = true;
		error = null;
		status = 'Saving…';
		try {
			const out = await withStepUp(() =>
				change(call, (lines) => confirm!.ask({ title, lines: ['This changes who can reach whom:', ...lines], confirm: button }))
			);
			status = out ? saved(out) : 'Nothing was changed.';
			if (out) await load();
		} catch (e) {
			const msg = await loadErrorMessage(e);
			status = '';
			if (msg !== undefined) {
				error = msg;
				await tick();
				alerts?.focus();
			}
		} finally {
			busy = false;
		}
	}
	async function create() {
		const answer = await form!.ask({
			title: 'Add a shared network',
			lines: ['Services of different projects on this server can then reach each other, once you put them in it on a project’s Networks page.'],
			label: 'Name',
			value: '',
			hint: 'Lower case letters, digits and dashes.',
			confirm: 'Add network'
		});
		if (answer.ok) await run((c) => actionCall('networks.shared_create', { ...on(), name: answer.value, confirm: c } as never), `Add ${answer.value}?`, 'Add network');
	}
	const remove = (id: number, name: string) => run((c) => actionCall('networks.shared_delete', { ...on(), network: id, confirm: c } as never), `Remove ${name}?`, 'Remove network');

	/** Docker's names cannot be read by a person: what each is for, with the real name under it. */
	function title(n: DockerNetworks['networks'][number]) {
		switch (n.kind) {
			case 'web':
				return 'Website access';
			case 'web_off':
				return 'Website access, without internet';
			case 'project':
				return `Project ${n.project}`;
			case 'own':
				return `${n.name} of project ${n.project}`;
			default:
				return `Shared: ${n.name}`;
		}
	}
</script>

<Alerts {error} {status} bind:this={alerts} />

<Card id="made" title="Made by ServerDock">
	{#snippet actions()}<GuideLink href={docUrl('guides/networks/')} about="networks" />{#if data && !data.unsupported}<button type="button" onclick={create}>Add shared network</button>{/if}{/snippet}
	{#if !data}
		<p class="note">{error ? 'Status unknown: could not read the networks.' : 'Reading the networks…'}</p>
	{:else}
		{#if data.unsupported}<p>{data.unsupported}.</p>{/if}
		<ul role="list">
			{#each data.networks ?? [] as n (n.docker_name)}
				<li>
					<div><b>{title(n)}</b><code>{n.docker_name}</code>{#if n.subnet}<span class="small">{n.subnet}</span>{/if}</div>
					<p>{(n.members ?? []).length ? list((n.members ?? []).map((m) => `${m.project}/${m.service}`)) : 'No services'}</p>
					{#if n.kind === 'shared' && !data.unsupported}<button type="button" onclick={() => remove(n.id!, n.name!)}>Remove<span class="sr"> {n.name}</span></button>{/if}
				</li>
			{/each}
		</ul>
	{/if}
</Card>

<ConfirmDialog bind:this={confirm} />
<FormDialog bind:this={form} />

<style>
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 1.25rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line-2);
		overflow-wrap: anywhere;
	}
	li div {
		display: grid;
		min-width: 0;
		flex: 0 1 20rem;
	}
	li p {
		flex: 1 1 14rem;
		margin: 0;
	}
</style>
