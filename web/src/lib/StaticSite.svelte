<script lang="ts">
	// General tab of a static site (plan 0043 C): files that the proxy serves. No container, so no usage and no commands.
	import Card from './Card.svelte';
	import DomainState from './DomainState.svelte';
	import { isAdmin } from './me.svelte';
	import { appAddress, servicePath } from './services';
	import type { ServiceCtx } from './servicectx.svelte';
	import { absolute } from './time';
	import UpdateCard from './UpdateCard.svelte';

	let { ctx }: { ctx: ServiceCtx } = $props();
	const svc = $derived(ctx.service!);
	const site = $derived(svc.static!);
	const live = $derived(ctx.live);
</script>

<Card landmark={false} subpage id="c-site" title="Static site" testid="card-site">
	<p>{#if svc.state === 'published' && live}Published: version #{live.number}, live since {absolute(live.finished_at || live.created_at)}.{:else if svc.state === 'not_deployed'}Nothing is published yet.{:else if svc.state === 'missing'}The files of the live version are gone.{:else if svc.state === 'moved'}This app was moved to another server, so nothing is published here.{:else}Whether the files are served is not known. Use Refresh to ask again.{/if}</p>
	<dl class="kv">
		<dt>Folder</dt>
		<dd><code>{site.dir}</code> {site.dir.startsWith('/') ? 'of the image' : 'of the repository'}</dd>
		<dt>Unknown addresses</dt>
		<dd>{site.spa ? 'Get index.html (single-page app)' : 'Get 404.html, or a plain “not found”'}</dd>
		<dt>Address</dt>
		<dd>
			{#each svc.domains ?? [] as d (d.name)}<a href="https://{d.name}" target="_blank" rel="noopener noreferrer">{d.unicode || d.name}<span class="sr"> (opens the site)</span></a> <DomainState domain={d} /><br />{/each}
			{#if svc.public_port}<code>{appAddress(svc.public_port)}</code> (plain HTTP){:else if !svc.domains?.length}None yet.{#if isAdmin()}{' '}<a href="{servicePath(svc)}/domains">Add a domain</a>{/if}{/if}
		</dd>
	</dl>
	{#if svc.route_error}<p>Route problem: {svc.route_error}</p>{/if}
	<p class="hint">ServerDock serves these files itself: no container runs, so there is nothing to restart and no usage to show.</p>
</Card>
{#if live}{#key ctx.ref}<UpdateCard service={ctx.ref} />{/key}{/if}

<style>
	dd,
	p {
		overflow-wrap: anywhere;
	}
</style>
