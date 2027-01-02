<script module lang="ts">
	import type { components } from './api-types';
	export type Recent = components['schemas']['DeploysRecentOutput']['deploys'][number];
</script>

<script lang="ts">
	// The newest deploys of every service (Home). The whole row opens the deploy.
	import Line from './Line.svelte';
	import ResponsiveTable from './ResponsiveTable.svelte';
	import { servicePath } from './services';
	import { took } from './tasks';
	import { absolute, relative } from './time';

	let { deploys, now }: { deploys: Recent[]; now: number } = $props();

	// A state this panel does not know is Unknown, never a success.
	const STATES: Record<string, { word: string; dot: string }> = {
		queued: { word: 'Queued', dot: '' },
		running: { word: 'Deploying', dot: 'busy' },
		succeeded: { word: 'Succeeded', dot: 'ok' },
		failed: { word: 'Failed', dot: 'bad' },
		cancelled: { word: 'Cancelled', dot: '' },
		superseded: { word: 'Replaced', dot: '' }
	};
	const state = (d: Recent) => (Object.hasOwn(STATES, d.status) ? STATES[d.status] : { word: 'Unknown', dot: '' });

	const parts = (service: string) => {
		const [project, name] = service.split('/');
		return { project, name };
	};
	/** The tag of the image, or the start of its digest. */
	function version(ref = ''): string {
		const [path, digest] = ref.split('@');
		const colon = path.lastIndexOf(':');
		if (colon > path.lastIndexOf('/')) return path.slice(colon + 1);
		return digest ? digest.replace('sha256:', '').slice(0, 12) : '';
	}
	const duration = (d: Recent) => (d.status === 'running' || d.status === 'queued' ? '' : took({ started_at: d.started_at ?? '', finished_at: d.finished_at }));
</script>

<div class="recent">
	<ResponsiveTable
		caption="Recent deploys, newest first"
		hideCaption
		columns={[
			{ key: 'service', label: 'Service' },
			{ key: 'version', label: 'Version' },
			{ key: 'status', label: 'Status' },
			{ key: 'took', label: 'Took' },
			{ key: 'when', label: 'When' }
		]}
		rows={deploys}
		rowKey={(d) => `${d.service}#${d.number}`}
		rowLabel={(d) => `${d.service}, deploy ${d.number}`}
		empty="No deploys yet."
	>
		{#snippet phone(d)}
			{const p = $derived(parts(d.service))}
			{const s = $derived(state(d))}
			<Line facts={[version(d.image_ref) || 'version unknown', duration(d) && `took ${duration(d)}`, relative(d.created_at, now)]}>
				{#snippet name()}<a href="{servicePath(p)}/deploys/{d.number}">{p.name} <span class="of">{p.project}</span><span class="sr">, deploy {d.number}</span></a>{/snippet}
				{#snippet badge()}<span class="st"><span class={['dot', s.dot]} aria-hidden="true"></span>{s.word}</span>{/snippet}
			</Line>
		{/snippet}
		{#snippet cell(d, key)}
			{#if key === 'service'}
				{const p = $derived(parts(d.service))}
				<a class="open" href="{servicePath(p)}/deploys/{d.number}"><b>{p.name}</b> <span class="of">{p.project}</span><span class="sr">, deploy {d.number}</span></a>
			{:else if key === 'version'}<code>{version(d.image_ref) || 'unknown'}</code>
			{:else if key === 'status'}
				{const s = $derived(state(d))}
				<span class="st"><span class={['dot', s.dot]} aria-hidden="true"></span>{s.word}</span>
			{:else if key === 'took'}{duration(d)}
			{:else}<time datetime={d.created_at} title={absolute(d.created_at)}>{relative(d.created_at, now)}</time>
			{/if}
		{/snippet}
	</ResponsiveTable>
</div>

<style>
	.recent :global(tr),
	.recent :global(.cards > li) {
		position: relative;
	}
	.recent :global(tbody tr:hover),
	.recent :global(.cards > li:hover) {
		background: var(--surface-2);
	}
	.open {
		text-decoration: none;
	}
	.open::after {
		content: '';
		position: absolute;
		inset: 0;
	}
	.of {
		margin-left: 0.25rem;
		color: var(--muted);
		font-weight: 400;
	}
	.st {
		display: inline-flex;
		align-items: center;
		gap: 0.4375rem;
		white-space: nowrap;
	}
</style>
