<script lang="ts">
	// A service on the board of its project: the whole card is its link; the link of the last deploy stays above it.
	import Icon from './Icon.svelte';
	import Mark from './Mark.svelte';
	import StateBadge from './StateBadge.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import type { Link } from './projectgraph';
	import { appAddress, attentionOf, deployPath, deployStatusInfo, servicePath, type Service } from './services';
	import { absolute, relative } from './time';
	import { builtHere } from './versions';

	let { s, uses, now }: { s: Service; uses: Link[]; now: number } = $props();
	const bad = $derived(attentionOf(s).length > 0);
	const l = $derived(s.last_deploy);
	const kind = $derived(s.database ? 'Database' : s.static ? 'Static site' : s.git ? 'Built from Git' : builtHere(s.image_ref) ? 'Uploaded folder' : s.image_ref);
	const address = $derived.by(() => {
		const d = s.domains?.find((x) => x.primary) ?? s.domains?.[0];
		return d ? d.unicode || d.name : s.public_port ? appAddress(s.public_port) : '';
	});
</script>

<div class={['sc', { bad }]}>
	<div class="top">
		<span class={['sq', { db: s.database }]} aria-hidden="true"><Icon name={s.database ? 'databases' : s.static ? 'globe' : 'services'} /></span>
		<div class="nm">
			<h2><a href={servicePath(s)}>{s.name}</a></h2>
			<span class="kind">{kind}</span>
		</div>
	</div>
	<div><StateBadge state={s.state} instances={s.instances} /></div>
	{#if address}<span class="addr"><Icon name="globe" />{address}</span>{:else}<span class="addr">{s.database ? 'Reached by the project’s services' : 'Not exposed'}</span>{/if}
	{#if uses.length}<p class="uses">Uses {#each uses as u, i (u.to)}{i ? ', ' : ''}<b title={u.names.join(', ')}>{u.to}</b>{/each}</p>{/if}
	<p class="last">
		{#if l}
			{const m = $derived(deployStatusInfo(l.status))}
			{const at = $derived(l.finished_at ?? l.created_at)}
			<a href={deployPath(s.project, s.name, l.number)}>Deploy #{l.number}<span class="sr"> of {s.name}</span></a>
			<span class={{ wrong: l.status === 'failed' }}><Mark symbol={m.symbol} icon={m.icon} /> {l.status === 'running' ? 'Deploying' : m.word}</span>
			<time datetime={at} title={absolute(at)}>{relative(at, now)}</time>
		{:else}Never deployed{/if}
	</p>
	{#if s.oom || s.restore_held}<p class="why"><StatusIcon name="warn" /> {s.restore_held ? 'Held after a restore' : 'Ran out of memory'}</p>{/if}
</div>

<style>
	.sc {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
		height: 100%;
		min-width: 0;
		padding: 1rem;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface);
	}
	.sc:hover {
		border-color: var(--field);
	}
	.sc.bad {
		border-color: var(--red);
	}
	.top {
		display: flex;
		align-items: center;
		gap: 0.75rem;
	}
	.sq {
		display: grid;
		place-items: center;
		flex: none;
		width: 2.25rem;
		height: 2.25rem;
		border: 1px solid;
		border-radius: 0.5rem;
		background: var(--surface-soft);
		color: var(--code-name);
	}
	.sq.db {
		color: var(--code-value);
	}
	.nm {
		min-width: 0;
	}
	h2 {
		margin: 0;
		font-size: 1rem;
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	h2 a {
		text-decoration: none;
	}
	h2 a::after {
		content: '';
		position: absolute;
		inset: 0;
		border-radius: 0.625rem;
	}
	h2 a:focus-visible {
		outline: none;
	}
	h2 a:focus-visible::after {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	.kind,
	.addr,
	.uses {
		color: var(--muted);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.kind {
		display: block;
	}
	.uses {
		margin: 0;
	}
	.uses b {
		color: var(--text);
		font-weight: 600;
	}
	.addr {
		display: flex;
		align-items: center;
		gap: 0.375rem;
	}
	.addr :global(.icon) {
		width: 0.875rem;
		height: 0.875rem;
	}
	.last {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0 0.625rem;
		margin: auto -1rem -1rem;
		padding: 0.25rem 1rem;
		min-height: var(--target);
		border-top: 1px dashed var(--line-2);
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.last a {
		position: relative;
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.last time {
		margin-left: auto;
	}
	.wrong {
		color: var(--red);
		font-weight: 600;
	}
	.why {
		order: -1;
		margin: 0;
		font-weight: 600;
	}
	@media (forced-colors: active) {
		.sc.bad {
			border-width: 3px;
		}
	}
</style>
