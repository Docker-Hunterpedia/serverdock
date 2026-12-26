<script lang="ts">
	// A secret that is answered once (a deploy hook's, a preview webhook's). While it is not marked as saved, the page
	// is not left: in-app navigation and closing the tab wait, and Sign out asks first (flow.svelte guard).
	import { beforeNavigate } from '$app/navigation';
	import { onDestroy, tick, type Snippet } from 'svelte';
	import { copyText } from './copy';
	import { guard as unsaved } from './flow.svelte';
	import StatusIcon from './StatusIcon.svelte';

	type Props = {
		secret: string;
		/** The heading is `{id}-h`; the caller focuses it when the secret appears. */
		id: string;
		title: string;
		level: 3 | 4;
		testid: string;
		/** What to do with it. */
		children: Snippet;
		say: (message: string) => void;
		onhide: () => void;
	};
	let { secret, id, title, level, testid, children, say, onhide }: Props = $props();

	let saved = $state(false);
	let copied = $state(false);
	$effect(() => {
		unsaved.unsavedSecret = !saved;
	});
	onDestroy(() => (unsaved.unsavedSecret = false));

	beforeNavigate((nav) => {
		// Signing out and an ended session go through: the sign-out has asked already.
		const to = nav.to?.url.pathname ?? '';
		if (!saved && unsaved.unsavedSecret && nav.type !== 'leave' && !to.startsWith('/signed-out') && !to.startsWith('/login')) {
			nav.cancel();
			// Emptied first, so that the same words are said again; the focus brings the box into view.
			say('');
			void tick().then(() => {
				say('Tick "I have saved the secret" before you leave this page. It is not shown again.');
				document.getElementById(`${id}-h`)?.focus();
			});
		}
	});
	function beforeUnload(e: BeforeUnloadEvent) {
		if (!saved) e.preventDefault();
	}
	async function copy() {
		copied = await copyText(secret);
		say(copied ? 'Secret copied.' : 'Could not copy. Select the text and copy it yourself.');
	}
</script>

<svelte:window onbeforeunload={beforeUnload} />

<section aria-labelledby="{id}-h" data-testid={testid}>
	<svelte:element this={`h${level}`} id="{id}-h" tabindex="-1">{title}</svelte:element>
	<p><strong><StatusIcon name="warn" /> You will not see this again. {@render children()}</strong></p>
	<p><code class="brk">{secret}</code></p>
	<div class="actions">
		<button type="button" onclick={copy}>Copy secret</button>
		{#if copied}<span aria-hidden="true">Copied</span>{/if}
	</div>
	<p><label class="chk"><input type="checkbox" bind:checked={saved} /> I have saved the secret</label></p>
	{#if saved}<div class="actions"><button type="button" onclick={onhide}>Hide the secret</button></div>{/if}
</section>

<style>
	section {
		margin: 0.75rem 0;
		padding: 0.75rem 1rem;
		border: 2px solid var(--text);
		border-radius: 0.625rem;
	}
	section > :global(h3),
	section > :global(h4) {
		margin: 0 0 0.5rem;
		font-size: 1rem;
	}
</style>
