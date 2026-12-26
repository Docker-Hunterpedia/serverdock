<script lang="ts">
	// Settings of a static site (services.set_static): the folder and the single-page choice. The next deploy uses them.
	import { untrack } from 'svelte';
	import { ApiError, Cancelled, runAction, withStepUp } from './api';
	import Alerts from './Alerts.svelte';
	import Field from './Field.svelte';
	import { mark, type ConfigFile } from './configfile';
	import { unlessLost } from './labels';
	import type { ServiceCtx } from './servicectx.svelte';

	let { ctx, config }: { ctx: ServiceCtx; config?: ConfigFile } = $props();
	let dir = $state(untrack(() => ctx.service!.static!.dir));
	let spa = $state(untrack(() => ctx.service!.static!.spa));
	let summary: string | null = $state(null);
	let status = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		busy = true;
		summary = null;
		status = 'Saving…';
		const ref = ctx.ref;
		try {
			const out = await withStepUp(() => runAction<{ notice?: string }>('services.set_static', { service: ref, dir: dir.trim(), spa }), `to change what ${ref} publishes`, 'Save settings');
			status = out.notice ?? 'Saved.';
			await ctx.load(false);
		} catch (err) {
			if (err instanceof Cancelled) return void (status = 'Cancelled. Nothing was saved. What you typed is still here.');
			if (!(err instanceof ApiError)) throw err;
			status = '';
			if (err.status === 401) return void (await ctx.fail(err));
			summary = unlessLost(err.code, 'Nothing was saved: ', err.message);
			await alerts?.focus();
		} finally {
			busy = false;
		}
	}
</script>

<section aria-labelledby="h-fields">
	<h2 id="h-fields" tabindex="-1" data-subpage>Static site</h2>
	<p class="note">Changes are saved now and used by the next deploy or build.</p>
	<Alerts error={summary} {status} bind:this={alerts} />
	<form novalidate onsubmit={save} data-hold={busy} oninput={() => ((summary = null), (status = ''))}>
		<Field id="s-dir" label="Folder with the files" bind:value={dir} hint={`A folder of the image starts with /, such as /usr/share/nginx/html. A folder of the repository does not, such as dist.${mark(config, 'static.dir')}`} describedby="s-dir-public" />
		<p id="s-dir-public" class="hint">Everything with an ordinary name in this folder becomes public: backup files, source maps and config files too.</p>
		<label class="chk"><input type="checkbox" bind:checked={spa} aria-describedby={mark(config, 'static.spa') ? 's-spa-file' : undefined} /> Single-page app: an unknown address gets index.html</label>
		{#if mark(config, 'static.spa')}<p id="s-spa-file" class="hint">{mark(config, 'static.spa')}</p>{/if}
		<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save settings</button></div>
	</form>
</section>

<style>
	section {
		overflow-wrap: anywhere;
	}
</style>
