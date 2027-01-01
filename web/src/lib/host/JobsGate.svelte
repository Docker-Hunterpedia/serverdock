<script lang="ts">
	// What a page of the server needs before it can show anything: the server buttons (plan 0049). Off, it says so and turns
	// them on where the panel can, or gives the command.
	import { tick, type Snippet } from 'svelte';
	import Card from '../Card.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import { runAction } from '../api';
	import HostRun from './HostRun.svelte';
	import { followEnable, JOBS_OFF } from './jobs';
	import { onServerPages, readOwn, srv } from './current.svelte';

	let { children }: { children: Snippet } = $props();
	let run: HostRun | undefined = $state();
	const j = $derived(srv.jobs);

	/** The button goes with the error: the heading takes the focus. */
	async function retry(e: Event) {
		const button = e.currentTarget as HTMLElement;
		await readOwn();
		await tick();
		if (!button.isConnected && document.activeElement === document.body) document.querySelector<HTMLElement>('#main h1')?.focus();
	}
	const enable = () =>
		run?.ask({
			title: 'Turn on the server buttons?',
			happens: 'Administrators can then run a short, fixed list of jobs on this server: restart a service, free space, set the time zone, make a swap file and the like. A few of them, such as an SSH key, give access to the server.',
			keeps: 'No free command can be sent. Nothing of it uses memory while you do not use it, and each job is in the activity log.',
			confirm: 'Turn on server buttons',
			code: 'recent',
			doing: 'Turning on the server buttons',
			steps: [{ label: 'Setting them up on the server', go: async () => ({ follow: followEnable((await runAction<{ job: number }>('host.jobs_enable')).job) }) }],
			done: 'The server buttons are on.',
			failed: 'The server buttons are not on.',
			onend: () => void (onServerPages() && readOwn())
		});
</script>

<HostRun bind:this={run} />
{#if j?.state === 'on'}
	{@render children()}
{:else}
	<Card id="jobs-gate" title="Server buttons" testid="jobs-gate" landmark={false}>
		{#if j}
			<p>{JOBS_OFF[j.state] ?? JOBS_OFF.unavailable}</p>
			{#if j.setup?.state === 'failed' && j.setup.message}<p><StatusIcon name="warn" /> The last try did not work: {j.setup.message}</p>{/if}
			{#if j.can_enable}<button type="button" class="primary" onclick={enable}>Turn on server buttons</button>
			{:else if j.command}<p>Run this on the server: <code>{j.command}</code></p>{/if}
			<!-- Only where the buttons were never on, as after an update: Repair is one of them, so it comes second. -->
			{#if j.state === 'not_set_up'}<p>If this server was installed with ServerDock 0.2.1 or older, then press Repair ServerDock in the Server menu once, after the buttons are on.</p>{/if}
		{:else if srv.jobsError}
			<p role="alert"><StatusIcon name="error" /> {srv.jobsError}</p>
			<button type="button" onclick={retry}>Try again</button>
		{:else}<p class="note">Reading…</p>{/if}
	</Card>
{/if}

<style>
	p {
		max-width: 44rem;
	}
</style>
