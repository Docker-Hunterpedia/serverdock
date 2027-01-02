<script lang="ts">
	// A card of the Settings home (plan 0027 D2): the whole card is one link. Its name is the title, then the description,
	// then the status line. The icon box and the chevron are decoration. The status line is always a status icon plus words.
	import Icon, { type NavIcon } from './Icon.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import type { Status } from './settings';
	let { title, href, blurb, icon, status }: { title: string; href: string; blurb: string; icon: NavIcon; status?: Status } = $props();
</script>

<a {href} class="scard">
	<span class="sc-box" aria-hidden="true">
		<Icon name={icon} />
	</span>
	<b class="sc-title">{title}</b>
	<svg class="sc-chev" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="m9 6 6 6-6 6" /></svg>
	<span class="sc-desc">{blurb}</span>
	{#if status}<span class="sc-status"><span class="ic"><StatusIcon name={status.icon} /></span><span>{status.text}</span></span>{/if}
</a>

<style>
	.scard {
		position: relative;
		display: grid;
		grid-template-columns: 2.5rem minmax(0, 1fr) 1rem;
		gap: 0.25rem 0.75rem;
		align-items: start;
		align-content: start;
		height: 100%;
		padding: 0.875rem 1rem;
		color: var(--text);
		text-decoration: none;
		background: var(--surface);
		border: 1px solid var(--line);
		border-radius: 0.75rem;
	}
	.scard:hover {
		border-color: var(--field);
	}
	.scard:hover .sc-title {
		text-decoration: underline;
	}
	.sc-box {
		grid-row: 1 / 4;
		display: grid;
		place-items: center;
		width: 2.5rem;
		height: 2.5rem;
		background: var(--surface-2);
		border-radius: 0.625rem;
	}
	.sc-title {
		font-size: 0.9375rem;
	}
	.sc-chev {
		grid-column: 3;
		grid-row: 1;
		width: 1rem;
		height: 1rem;
		margin-top: 0.2rem;
		fill: none;
		stroke: var(--faint);
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
	.sc-desc {
		grid-column: 2 / 4;
		font-size: 0.8125rem;
		color: var(--muted);
	}
	.sc-status {
		grid-column: 2 / 4;
		display: flex;
		gap: 0.375rem;
		align-items: flex-start;
		margin-top: 0.25rem;
		font-size: 0.8125rem;
		font-weight: 600;
	}
	.ic {
		display: inline-flex;
		margin-top: 0.15rem;
	}
	/* A phone: a row of a list, with the icon, the name and one grey line. */
	@media (max-width: 56.24rem) {
		.scard {
			grid-template-columns: 2rem minmax(0, 1fr) 1rem;
			gap: 0 0.75rem;
			align-content: center;
			min-height: 3.5rem;
			padding: 0.625rem 0.875rem;
			border: 0;
			border-radius: 0;
			background: none;
		}
		.sc-box {
			grid-row: 1 / 3;
			align-self: center;
			width: 2rem;
			height: 2rem;
			border-radius: 0.5rem;
		}
		.sc-title {
			align-self: end;
		}
		.sc-chev {
			grid-row: 1 / 3;
			align-self: center;
			margin: 0;
		}
		.sc-desc,
		.sc-status {
			grid-column: 2;
			margin: 0;
			color: var(--muted);
			font-weight: 400;
			line-height: 1.4;
		}
		/* With a status the line is the status; what the page is for stays in the link's name. */
		.scard:has(.sc-status) .sc-desc {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}
		.scard:has(.sc-status) .sc-title {
			align-self: end;
		}
	}
	@media (forced-colors: active) {
		.scard {
			border-color: CanvasText;
		}
	}
</style>
