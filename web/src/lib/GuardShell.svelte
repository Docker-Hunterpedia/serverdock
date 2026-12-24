<script lang="ts">
	// What the app protection pages of ShieldDock share: the heading, the way between them, one
	// error and one status region, and the fresh code.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick, type Snippet } from 'svelte';
	import Alerts from './Alerts.svelte';
	import PageHeading from './PageHeading.svelte';
	import StepUpDialog from './StepUpDialog.svelte';
	import { ApiError, Cancelled, UNREACHABLE, setStepUpHandler, signedOutReason, unknownOutcome } from './api';

	let { title, sub, onrefresh, children }: { title: string; sub: string; onrefresh: () => void; children: Snippet } = $props();
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let links: { id: string; text: string }[] = $state([]);

	onMount(() => setStepUpHandler((why, verb) => stepUp!.ask(why, verb)));
	onDestroy(() => setStepUpHandler(undefined));

	export async function say(t: string) {
		error = null;
		status = '';
		await tick();
		status = t;
	}
	export async function alert(t: string, to: { id: string; text: string }[] = []) {
		status = '';
		error = t;
		links = to;
		await tick();
		alerts?.focus();
	}
	/** A failed read says so; a failed change (`check` says how to see what happened) never claims more than is known. */
	export async function fail(e: unknown, what: string, check?: string) {
		if (e instanceof DOMException && e.name === 'AbortError') return;
		if (e instanceof Cancelled) return say('Cancelled. Nothing was changed.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await alert(e.code === 'network' ? `${what} ${check ? unknownOutcome(check) : UNREACHABLE}` : `${what} ${e.message}`);
	}

	const PAGES = [
		['/shield/apps', 'App protection'],
		['/shield/bans', 'Bans'],
		['/shield/network', 'Network data'],
		['/shield/cloudflare', 'Cloudflare lookups']
	];
</script>

<StepUpDialog bind:this={stepUp} />

<nav aria-label="Breadcrumb">
	<ol class="crumbs" role="list">
		<li><a href="/shield">ShieldDock</a></li>
		<li><span aria-current="page">{title}</span></li>
	</ol>
</nav>
<div class="head">
	<div>
		<PageHeading>{title}</PageHeading>
		<p class="sub">{sub}</p>
	</div>
	<div class="actions"><button type="button" onclick={onrefresh}>Refresh</button></div>
</div>

<nav aria-label="App protection pages" class="tabstrip">
	<ul role="list">
		{#each PAGES as [href, label] (href)}<li><a {href} aria-current={page.url.pathname === href ? 'page' : undefined}>{label}</a></li>{/each}
	</ul>
</nav>

<Alerts bind:this={alerts} {error} {links} {status} />

{@render children()}
