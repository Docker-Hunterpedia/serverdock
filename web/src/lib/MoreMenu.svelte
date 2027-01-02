<script lang="ts" module>
	import type { NavIcon } from './Icon.svelte';
	/** off: not available just now; it stays in the list, says why when picked, and is described by that id. */
	export type MoreItem = { label: string; icon: NavIcon; danger?: boolean; off?: boolean; why?: string } & ({ href: string; /** Opens in a new tab. */ external?: boolean; onpick?: never } | { href?: never; onpick: () => void });
</script>

<script lang="ts">
	// The "⋯" button of a project or a service: what is done less often. Escape, a press outside and moving the
	// focus away close it.
	import Icon from './Icon.svelte';

	let { label, items }: { label: string; items: MoreItem[] } = $props();
	let open = $state(false);
	// A "⋯" of one entry would only hide it: the entry is then the button itself.
	const only = $derived(items.length === 1 ? items[0] : undefined);
	const whose = $derived(label.replace(/^(Actions|More) for /, ''));
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	function keydown(e: KeyboardEvent) {
		if (e.key !== 'Escape' || !open) return;
		e.preventDefault();
		open = false;
		button?.focus();
	}
	function pick(run?: () => void) {
		open = false;
		button?.focus(); // a dialog that opens now gives focus back here
		run?.();
	}
	const outside = (e: PointerEvent) => {
		if (open && !(root && e.composedPath().includes(root))) open = false;
	};
	const left = (e: FocusEvent) => {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) open = false;
	};
</script>

<svelte:window onpointerdown={outside} />

{#if only?.href}
	<a class="button" href={only.href}><Icon name={only.icon} />{only.label}<span class="sr">: {whose}</span></a>
{:else if only}
	<button type="button" aria-disabled={only.off ? 'true' : undefined} aria-describedby={only.off ? only.why : undefined} onclick={() => only.onpick?.()}><Icon name={only.icon} />{only.label}<span class="sr">: {whose}</span></button>
{:else if items.length}
	<!-- svelte-ignore a11y_no_static_element_interactions (Escape and focus leaving, of the controls inside) -->
	<div class="more-menu" bind:this={root} onkeydown={keydown} onfocusout={left}>
		<button type="button" bind:this={button} aria-expanded={open} title="More" onclick={() => (open = !open)}><Icon name="more" /><span class="sr">{label}</span></button>
		{#if open}
			<ul role="list">
				{#each items as it (it.label)}
					<li>{#if it.href}<a href={it.href} target={it.external ? '_blank' : undefined} rel={it.external ? 'noopener noreferrer' : undefined} class={{ danger: it.danger }} onclick={() => { if (it.external) button?.focus(); open = false; }}><Icon name={it.icon} /> {it.label}{#if it.external}<span class="sr"> (opens in a new tab)</span>{/if}</a>{:else}<button type="button" class={['item', { danger: it.danger }]} aria-disabled={it.off ? 'true' : undefined} aria-describedby={it.why} onclick={() => pick(it.onpick)}><Icon name={it.icon} /> {it.label}</button>{/if}</li>
				{/each}
			</ul>
		{/if}
	</div>
{/if}

<style>
	.more-menu {
		position: relative;
		z-index: 2;
	}
	.more-menu > button {
		display: grid;
		place-items: center;
		width: var(--target);
		padding: 0;
	}
	ul {
		position: absolute;
		top: calc(100% + 0.375rem);
		right: 0;
		z-index: 12;
		width: max-content;
		min-width: 12rem;
		max-width: min(18rem, 80vw);
		margin: 0;
		padding: 0.375rem;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--surface);
		list-style: none;
	}
	a,
	.item {
		display: flex;
		align-items: center;
		justify-content: flex-start;
		gap: 0.625rem;
		min-height: var(--target);
		padding: 0 0.625rem;
		border-radius: 0.375rem;
		font-weight: 500;
		text-decoration: none;
	}
	.item {
		width: 100%;
		border: 0;
		background: none;
		color: var(--text);
		text-align: left;
	}
	a:hover,
	.item:hover {
		background: var(--surface-2);
	}
	.item[aria-disabled='true'] {
		color: var(--muted);
	}
	.danger {
		color: var(--danger);
	}
</style>
