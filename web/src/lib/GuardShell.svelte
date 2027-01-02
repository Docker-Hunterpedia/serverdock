<script lang="ts">
	import RefreshButton from './RefreshButton.svelte';
	// What the app protection pages of ShieldDock share: the heading, the way between them, one
	// error and one status region.
	import { goto } from '$app/navigation';
	import { tick, type Snippet } from 'svelte';
	import Alerts from './Alerts.svelte';
	import ShieldTabs from './ShieldTabs.svelte';
	import PageHeading from './PageHeading.svelte';
	import GuideLink from './GuideLink.svelte';
	import { ApiError, UNREACHABLE, signedOutReason, unknownOutcome } from './api';

	let { title, sub, onrefresh, guide, children }: { title: string; sub: string; onrefresh: () => void; guide?: { href: string; about: string }; children: Snippet } = $props();
	let alerts: Alerts | undefined = $state();
	let error: string | null = $state(null);
	let status = $state('');
	let links: { id: string; text: string }[] = $state([]);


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
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await alert(e.code === 'network' ? `${what} ${check ? unknownOutcome(check) : UNREACHABLE}` : `${what} ${e.message}`);
	}
</script>


<div class="head">
	<div>
		<p class="eyebrow"><a href="/shield">ShieldDock</a></p>
		<PageHeading>{title}</PageHeading>
		<p class="sub">{sub}</p>
	</div>
	<div class="actions">{#if guide}<GuideLink href={guide.href} about={guide.about} />{/if}<RefreshButton onclick={onrefresh} /></div>
</div>

<ShieldTabs />

<Alerts bind:this={alerts} {error} {links} {status} />

{@render children()}
