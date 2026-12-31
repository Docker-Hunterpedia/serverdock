<script lang="ts">
	// The networks ServerDock made on one server (plan 0053), above Docker's own list. Shared networks are made and
	// removed here; a project's own are changed on its Networks page.
	import { onDestroy, onMount, tick } from 'svelte';
	import { actionCall, runAction, withStepUp, type ActionCall } from '../api';
	import Alerts from '../Alerts.svelte';
	import Card from '../Card.svelte';
	import ConfirmReach from './ConfirmReach.svelte';
	import FormDialog from '../FormDialog.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import GuideLink from '../GuideLink.svelte';
	import { docUrl } from '../site';
	import { loadErrorMessage } from '../services';
	import { change, grouped, list, saved, type DockerNetworks } from './networks';

	let { server = '' }: { server?: string } = $props();
	let data: DockerNetworks | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let busy = false;
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmReach | undefined = $state();
	let form: FormDialog | undefined = $state();
	let members: HTMLParagraphElement | undefined = $state();
	const ctrl = new AbortController();
	const on = () => (server ? { server } : {});

	async function load() {
		error = null;
		try {
			data = await runAction<DockerNetworks>('docker.networks', on(), ctrl.signal);
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) error = msg;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl.abort());

	/** Answers '' when done, undefined when the person said no, else the error. */
	async function run(call: (confirm?: string[]) => ActionCall, q: { title: string; button: string; lead: string; danger?: boolean }): Promise<string | undefined> {
		if (busy) return undefined;
		busy = true;
		error = null;
		status = 'Checking what this changes…';
		let parted = false;
		try {
			const out = await withStepUp(() =>
				change(call, async (lines) => {
					const yes = await confirm!.ask({ ...q, lines });
					parted = yes && grouped(lines).stop.length > 0;
					return yes;
				})
			);
			if (!out) {
				status = 'Nothing was changed.';
				return undefined;
			}
			const said = saved(out, parted);
			await load();
			status = said;
			return '';
		} catch (e) {
			status = '';
			return await loadErrorMessage(e);
		} finally {
			busy = false;
		}
	}
	async function create() {
		let made = false;
		// The dialog stays, with the name, until the network is there.
		await form!.ask(
			{
				title: 'Add a shared network',
				lines: ['Services of different projects on this server can then reach each other, once you put them in it on a project’s Networks page.'],
				label: 'Name',
				value: '',
				hint: 'Lower case letters, digits and dashes, starting with a letter.',
				invalid: 'Enter a name.',
				confirm: 'Add network'
			},
			async (name) => {
				if (!/^[a-z][a-z0-9-]{0,29}$/.test(name)) return 'Use lower case letters, digits and dashes, starting with a letter.';
				const msg = await run((c) => actionCall('networks.shared_create', { ...on(), name, confirm: c } as never), { title: `Add ${name}?`, button: 'Add network', lead: `A shared network ${name} is made.` });
				made = msg === '';
				return msg;
			}
		);
		if (made) status = 'Added. Put services in it on a project’s Networks page.';
	}
	async function remove(id: number, name: string) {
		const msg = await run((c) => actionCall('networks.shared_delete', { ...on(), network: id, confirm: c } as never), { title: `Remove the shared network ${name}?`, button: 'Remove network', lead: `The shared network ${name} is removed.`, danger: true });
		if (msg) {
			error = msg;
			await tick();
			alerts?.focus();
		} else if (msg === '') members?.focus(); // the row and its button are gone
	}

	const MEANS = {
		web: 'The bridge every app and database has for its way to the internet; the proxy reaches apps with a domain over it. Services do not reach each other over it.',
		web_off: 'The same, with no way to the internet.',
		project: 'Services of the project with no network of their own reach each other here.',
		own: 'A network of one project: its members reach each other.',
		shared: 'Services of different projects reach each other here, on every port.'
	};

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
		{#if error}<p><button type="button" onclick={load}>Try again</button></p>{/if}
	{:else}
		{#if data.doubt}<p class="doubt"><StatusIcon name="warn" /> {data.doubt.replace(/\.?$/, '.')}</p>{/if}
		<p class="note" tabindex="-1" bind:this={members}>Members are from the saved settings.</p>
		{#if data.unsupported}<p>{data.unsupported}.</p>{/if}
		<ul role="list">
			{#each data.networks ?? [] as n (n.docker_name)}
				<li>
					<div>
						<b>{#if n.project}<a href="/projects/{n.project}/networks">{title(n)}</a>{:else}{title(n)}{/if}</b><code>{n.docker_name}</code>{#if n.subnet}<span class="small">{n.subnet}</span>{/if}
					</div>
					<p>
						{(n.members ?? []).length ? list((n.members ?? []).map((m) => `${m.project}/${m.service}`)) : 'No services'}
						{#if n.pending?.length}<span class="small"><StatusIcon name="warn" /> Not applied yet: {list(n.pending)}.</span>{/if}
						<span class="small">{MEANS[n.kind as keyof typeof MEANS] ?? ''}</span>
					</p>
					{#if n.kind === 'shared' && !data.unsupported}<button type="button" onclick={() => remove(n.id!, n.name!)}>Remove<span class="sr"> {n.name}</span></button>{/if}
				</li>
			{/each}
		</ul>
	{/if}
</Card>

<ConfirmReach bind:this={confirm} />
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
		display: grid;
		flex: 1 1 14rem;
		margin: 0;
	}
	li div a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.doubt {
		font-weight: 600;
	}
</style>
