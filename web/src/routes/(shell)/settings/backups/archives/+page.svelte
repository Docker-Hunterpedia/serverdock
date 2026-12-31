<script lang="ts">
	// Settings > Backups > Archives (mockup 03): the archives on this server and the copies in the S3 bucket. Restoring has its
	// own page (plan 0054).
	import { getContext } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import type { MaintView } from '../../../../../lib/maintview.svelte';
	import { sizeText } from '../../../../../lib/maintenance';
	import { docUrl } from '../../../../../lib/site';
	import { absolute } from '../../../../../lib/time';
	const view = getContext<MaintView>('maint');
	const m = $derived(view.m);
</script>

{#if !m}
	{#if !view.error}<p class="note">Loading…</p>{:else}<div class="actions"><button type="button" onclick={() => view.load()}>Try again</button></div>{/if}
{:else}
	<div class="stack">
		<Card id="archives" title="Archives on this server">
			<p>
				Each holds the database, keys and certificates, encrypted with your passphrase. Your apps' volumes are not in it. Try or restore one on the <a href="/settings/backups/restore">Restore page</a>, or on the server's console, see
				<a href={docUrl('install/#state-backups-and-restore')} target="_blank" rel="noopener noreferrer">State backups and restore (opens the website)</a>.
			</p>
			{#if m.backup.archives.length}
				<ul class="rows act" role="list" data-testid="archives">
					{#each m.backup.archives as a (a.name)}<li><code>{a.name}</code> <small>{absolute(a.created)}, {sizeText(a.size)}</small></li>{/each}
				</ul>
			{:else}
				<p>No archive yet.</p>
			{/if}
		</Card>
		{#if m.backup.remote?.items?.length}
			<Card id="remote" title="Copies off this server">
				<ul class="rows act" role="list" data-testid="remote-copies">
					{#each m.backup.remote.items as c (c.name)}<li><code>{c.name}</code> <small>{absolute(c.uploaded_at)}, {sizeText(c.size)}{#if c.key_fp}{', needs the passphrase of key '}<code>{c.key_fp}</code>{/if}{#if c.kept_by_bucket}{', kept by the bucket'}{/if}</small></li>{/each}
				</ul>
			</Card>
		{/if}
	</div>
{/if}

<style>
	.rows small {
		display: block;
	}
</style>
