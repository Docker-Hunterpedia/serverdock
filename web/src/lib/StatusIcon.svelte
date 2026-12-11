<script lang="ts">
	// The status icons (plan 0025 D2): error, warning, high, info and ok, one meaning each, drawn inline with currentColor. The
	// tone comes from a class (app.css: --red, --amber, --info, --ok). The icon is decoration: it is hidden from the accessibility
	// tree and always sits beside a word, so a state is never colour or shape alone. `fingerprint` is the passkey button's
	// decoration, not a status. (The navigation icons are in Icon.svelte.)
	import type { IconName } from './mark';
	let { name, class: extra = '' }: { name: IconName | 'fingerprint'; class?: string } = $props();
</script>

<svg
	class="status-icon icon-{name} {extra}"
	data-icon={name}
	viewBox={name === 'fingerprint' ? '0 0 24 24' : '0 0 16 16'}
	aria-hidden="true"
	focusable="false"
>
	{#if name === 'error'}
		<circle cx="8" cy="8" r="6.75" /><path d="M8 4.6v4.1" /><circle cx="8" cy="11.3" r=".95" fill="currentColor" stroke="none" />
	{:else if name === 'warn'}
		<path d="M8 1.9 14.9 14H1.1Z" /><path d="M8 6.2v3.6" /><circle cx="8" cy="12" r=".9" fill="currentColor" stroke="none" />
	{:else if name === 'high'}
		<path d="M8 13.5V2.8" /><path d="M3.9 6.9 8 2.8l4.1 4.1" /><path d="M3 14.2h10" />
	{:else if name === 'info'}
		<circle cx="8" cy="8" r="6.75" /><path d="M8 7.3v4.2" /><circle cx="8" cy="4.8" r=".95" fill="currentColor" stroke="none" />
	{:else if name === 'ok'}
		<circle cx="8" cy="8" r="6.75" /><path d="m5.2 8.3 1.9 1.9 3.7-4" />
	{:else}
		<path d="M6.2 5.4A8.9 8.9 0 0 1 12 3.2c2.3 0 4.4.9 6 2.3M3.6 9.6a9 9 0 0 1 1-2.2M20.4 9.2c.4 1 .6 2.1.6 3.3v.8M5.6 15.8c.3-1 .4-2.1.4-3.3a6 6 0 0 1 10.4-4.1M17.8 10.8c.1.6.2 1.1.2 1.7 0 2.6-.4 5-1.3 7.2M8.6 19.8c.9-2.2 1.4-4.6 1.4-7.3a2 2 0 0 1 4 0c0 3.3-.6 6.4-1.8 9.2M14.9 15.5c-.2 1.6-.6 3.1-1.1 4.5" />
	{/if}
</svg>

<style>
	.status-icon {
		width: 1rem;
		height: 1rem;
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.5;
		stroke-linecap: round;
		stroke-linejoin: round;
		/* centred on the first line of the text beside it */
		vertical-align: -0.1875rem;
	}
	.icon-fingerprint {
		width: 1.25rem;
		height: 1.25rem;
		stroke-width: 1.7;
		color: inherit;
		vertical-align: -0.3rem;
	}
</style>
