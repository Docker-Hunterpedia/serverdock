<script lang="ts">
	// A state as a mark and a word; the colour is on the mark only.
	import StatusIcon from '../../StatusIcon.svelte';
	import { STATE_WORD, type State } from './state.svelte';
	let { state }: { state: State } = $props();
</script>

<span class="sw">
	{#if state === 'running'}<StatusIcon name="ok" />
	{:else if state === 'failed'}<StatusIcon name="error" />
	{:else}<span class="ring" class:spin={state !== 'stopped'} aria-hidden="true"></span>{/if}
	{STATE_WORD[state]}
</span>

<style>
	.sw {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 550;
		white-space: nowrap;
	}
	.ring {
		width: 0.875rem;
		height: 0.875rem;
		margin: 0.0625rem;
		border: 1.5px solid var(--muted);
		border-radius: 50%;
	}
	.spin {
		border-color: var(--info);
		border-right-color: transparent;
		animation: spin 0.9s linear infinite;
	}
	@keyframes spin {
		to {
			transform: rotate(1turn);
		}
	}
</style>
