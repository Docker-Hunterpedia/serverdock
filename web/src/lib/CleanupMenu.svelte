<script lang="ts">
	// "Clean up" of the Docker page: one button on every tab. Its panel says what each choice removes; a choice opens the
	// preview dialog (PruneDialog), which lists everything first. Escape, a press outside and leaving it close the panel.
	import Icon from './Icon.svelte';
	import { removesForeign, type Kind } from './docker';
	import type { DockerData } from './dockerdata.svelte';

	let { data }: { data: DockerData } = $props();
	let open = $state(false);
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();

	const KINDS: { kind: Kind; label: string; what: string }[] = [
		{ kind: 'containers', label: 'Stopped containers', what: 'Containers that do not run. Their volumes stay.' },
		{ kind: 'images', label: 'Unused images', what: 'Images no container uses. To use one again, download or build it again.' },
		{ kind: 'build_cache', label: "Docker's build cache", what: 'Saved steps of docker build. The next build is slower.' },
		{ kind: 'networks', label: 'Unused networks', what: 'Networks no container is in.' },
		{ kind: 'volumes', label: 'Unused volumes', what: 'Deletes the data in them for good.' }
	];
	const counts = $derived((data.inv?.cleanup ?? {}) as Partial<Record<Kind, number>>);
	const allowed = $derived(removesForeign(data.server, data.inv?.mode));

	function keydown(e: KeyboardEvent) {
		if (e.key !== 'Escape' || !open) return;
		e.preventDefault();
		open = false;
		button?.focus();
	}
	function pick(kind: Kind) {
		open = false;
		button?.focus(); // the dialog gives the focus back here
		data.openPrune(kind, button ?? null);
	}
	const outside = (e: PointerEvent) => {
		if (open && !(root && e.composedPath().includes(root))) open = false;
	};
	const left = (e: FocusEvent) => {
		if (e.relatedTarget && !root?.contains(e.relatedTarget as Node)) open = false;
	};
</script>

<svelte:window onpointerdown={outside} />

<!-- svelte-ignore a11y_no_static_element_interactions (Escape and focus leaving, of the controls inside) -->
<div class="clean" bind:this={root} onkeydown={keydown} onfocusout={left}>
	<button type="button" class="face" bind:this={button} aria-expanded={open} onclick={() => (open = !open)}><Icon name="broom" />Clean up<Icon name="chevron" /></button>
	{#if open}
		<div class="pop">
			{#if allowed}
				<p>Only things ServerDock did not make. You see the list first, and nothing is removed until you tick it and confirm.</p>
				<ul role="list">
					{#each KINDS as k (k.kind)}
						<li>
							{#if counts[k.kind] === 0}
								<div class="row none"><span><b>{k.label}</b><small>Nothing to clean up.</small></span></div>
							{:else}
								<button type="button" class="row" onclick={() => pick(k.kind)}><span><b>{k.label}{counts[k.kind] == null ? '' : ` (${counts[k.kind]})`}</b><small>{k.what}</small></span><Icon name="chevron" /></button>
							{/if}
						</li>
					{/each}
				</ul>
				<p class="own">ServerDock cleans up its own old images every day: <a href="/settings/housekeeping{data.server ? `?server=${encodeURIComponent(data.server)}` : ''}">Housekeeping</a></p>
			{:else}
				<p>Not offered from the panel on {data.server} in this mode. ServerDock's own unused images there are removed by its daily cleanup, or in <a href="/settings/housekeeping?server={encodeURIComponent(data.server)}">Settings › Housekeeping</a>.</p>
			{/if}
		</div>
	{/if}
</div>

<style>
	.clean {
		position: relative;
	}
	.face :global(.icon:last-child) {
		width: 0.875rem;
		height: 0.875rem;
		color: var(--muted);
	}
	.pop {
		position: absolute;
		top: calc(100% + 0.375rem);
		right: 0;
		z-index: 12;
		width: min(23rem, calc(100vw - 2rem));
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface-soft);
		white-space: normal;
	}
	p {
		margin: 0;
		padding: 0.75rem 0.875rem;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	ul {
		margin: 0;
		padding: 0.25rem;
		border-block: 1px solid var(--line-2);
		list-style: none;
	}
	li {
		margin: 0;
	}
	.row {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		width: 100%;
		min-height: var(--target);
		padding: 0.4375rem 0.625rem;
		border: 0;
		border-radius: 0.375rem;
		background: none;
		text-align: left;
		font-weight: 400;
	}
	.row span {
		flex: 1;
		min-width: 0;
	}
	.row b {
		display: block;
		font-weight: 600;
	}
	.row small {
		display: block;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.row :global(.icon) {
		flex: none;
		width: 0.875rem;
		height: 0.875rem;
		color: var(--muted);
		transform: rotate(-90deg);
	}
	button.row:hover {
		background: var(--surface-2);
	}
	.none b {
		color: var(--muted);
	}
	@media (max-width: 56.24rem) {
		.face {
			width: 100%;
		}
	}
</style>
