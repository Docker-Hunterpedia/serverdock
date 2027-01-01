<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	import type { IconName } from './mark';
	// The page's one assertive region (errors, with links to the fields at fault) and
	// its one status region (progress, copy confirmations, countdown steps). A failed
	// submit calls focus() so the summary is read and reachable. One link is drawn inline after the message; two or more are a list.
	type Props = { error?: string | null; links?: { id: string; text: string }[]; status?: string; statusIcon?: IconName;
		/** A warning under the status, in the same region, so that it is read out with it. */
		warning?: string;
		/** So that a field can name the warning as its description. */
		warningId?: string };
	let { error = null, links = [], status = '', statusIcon, warning, warningId }: Props = $props();
	let box: HTMLElement | undefined = $state();

	let statusBox: HTMLElement | undefined = $state();
	export function focus() {
		box?.focus();
	}
	/** Moves focus to the status region, so the result just said there is read out and the keyboard stays beside it. */
	export function focusStatus() {
		statusBox?.focus();
	}
	function toField(e: MouseEvent, id: string) {
		e.preventDefault();
		document.getElementById(id)?.focus();
	}
</script>

<div class="alerts">
	<div role="alert" tabindex="-1" bind:this={box} class={['alert', { shown: !!error }]}>
		{#if error}
			<p><StatusIcon name="error" /> {error}{#if links.length === 1}{' '}<a href="#{links[0].id}" onclick={(e) => toField(e, links[0].id)}>{links[0].text}</a>{/if}</p>
			{#if links.length > 1}
				<ul>
					{#each links as l, i (i)}
						<li><a href="#{l.id}" onclick={(e) => toField(e, l.id)}>{l.text}</a></li>
					{/each}
				</ul>
			{/if}
		{/if}
	</div>
	<div role="status" class="status" tabindex="-1" bind:this={statusBox}>{#if status && statusIcon}<StatusIcon name={statusIcon} /> {/if}{status}{#if warning}<p class="status-warning" id={warningId}><StatusIcon name="warn" /> {warning}</p>{/if}</div>
</div>
