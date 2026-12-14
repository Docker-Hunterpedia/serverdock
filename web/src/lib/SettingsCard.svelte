<script lang="ts">
	// A card of the Settings home (plan 0027 D2): the whole card is one link. Its name is the title, then the description,
	// then the status line. The icon box and the chevron are decoration. The status line is always a status icon plus words.
	import StatusIcon from './StatusIcon.svelte';
	import type { Status } from './settings';
	let { title, href, blurb, icon, status }: { title: string; href: string; blurb: string; icon: string; status: Status } = $props();
</script>

<a {href} class="scard">
	<span class="sc-box" aria-hidden="true">
		<svg viewBox="0 0 24 24" focusable="false">
			{#if icon === 'lockshield'}<path d="M12 3 4.5 6v5.5c0 4.6 3.2 8.2 7.5 9.5 4.3-1.3 7.5-4.9 7.5-9.5V6z" /><rect x="9" y="11" width="6" height="5" rx="1" /><path d="M10 11V9.5a2 2 0 0 1 4 0V11" />
			{:else if icon === 'monitor'}<rect x="3" y="4" width="18" height="12" rx="2" /><path d="M8 20h8M12 16v4" />
			{:else if icon === 'key'}<circle cx="8" cy="15" r="4" /><path d="m11 12 9-9M16 7l3 3M13.5 9.5l2 2" />
			{:else if icon === 'globe'}<circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3z" />
			{:else if icon === 'lock'}<rect x="5" y="10.5" width="14" height="10" rx="2" /><path d="M8 10.5V7.5a4 4 0 0 1 8 0v3" />
			{:else if icon === 'cert'}<path d="M14 3H6v17h7" /><path d="M14 3l5 5v4M14 3v5h5" /><circle cx="17.5" cy="16" r="3" /><path d="m16 18.6-.6 2.9 2.1-1.1 2.1 1.1-.6-2.9" />
			{:else if icon === 'bell'}<path d="M6 16v-5a6 6 0 0 1 12 0v5l1.5 2h-15z" /><path d="M10 20.5a2 2 0 0 0 4 0" />
			{:else if icon === 'pkg'}<path d="M4 7h16v13H4zM4 7l2-3h12l2 3M9.5 11h5" />
			{:else if icon === 'wrench'}<path d="M14.5 5.5a4 4 0 0 0-5.3 5.3L4 16v4h4l5.2-5.2a4 4 0 0 0 5.3-5.3l-2.6 2.6-2.4-.4-.4-2.4z" />
			{:else if icon === 'archive'}<rect x="3" y="4" width="18" height="5" rx="1" /><path d="M5 9v10a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V9M10 13h4" />
			{:else if icon === 'servers'}<rect x="3" y="3" width="18" height="7" rx="1.5" /><rect x="3" y="14" width="18" height="7" rx="1.5" /><path d="M7 6.5h.01M7 17.5h.01M12 10v4" />
			{:else if icon === 'refresh'}<path d="M20 11a8 8 0 0 0-14.3-4.3L4 8.5M4 4v4.5h4.5M4 13a8 8 0 0 0 14.3 4.3l1.7-1.8M20 20v-4.5h-4.5" />
			{:else}<rect x="3" y="13" width="18" height="7" rx="2" /><path d="M5 13 7.5 5h9L19 13M16.5 16.5h.01" />{/if}
		</svg>
	</span>
	<b class="sc-title">{title}</b>
	<svg class="sc-chev" viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="m9 6 6 6-6 6" /></svg>
	<span class="sc-desc">{blurb}</span>
	<span class="sc-status"><span class="ic"><StatusIcon name={status.icon} /></span><span>{status.text}</span></span>
</a>

<style>
	.scard {
		display: grid;
		grid-template-columns: 2.5rem minmax(0, 1fr) 1rem;
		gap: 0.25rem 0.75rem;
		align-items: start;
		height: 100%;
		padding: 0.875rem 1rem;
		color: var(--text);
		text-decoration: none;
		background: var(--surface);
		border: 1px solid var(--line2);
		border-radius: 0.875rem;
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
		background: var(--s2);
		border-radius: 0.625rem;
	}
	.sc-box svg {
		width: 1.25rem;
		height: 1.25rem;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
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
	@media (forced-colors: active) {
		.scard {
			border-color: CanvasText;
		}
	}
</style>
