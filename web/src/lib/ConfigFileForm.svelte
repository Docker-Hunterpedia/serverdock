<script lang="ts">
	// serverdock.toml (plan 0044, A): the switch, where the file is, and what the live version took from it.
	import { tick } from 'svelte';
	import { ApiError, runAction, withStepUp, Cancelled } from './api';
	import Alerts from './Alerts.svelte';
	import Field from './Field.svelte';
	import { fromWords, keyLabel, loweredLines, notUsedLines, type ConfigFile } from './configfile';
	import type { ServiceCtx } from './servicectx.svelte';
	import { mutationMessage } from './services';

	let { ctx, info = $bindable(), failed, reason }: { ctx: ServiceCtx; info: ConfigFile | undefined; failed: boolean; reason: (why: string) => void } = $props();

	let enabled = $state(false);
	let path = $state('');
	$effect(() => {
		enabled = info?.enabled ?? false;
		path = info?.path ?? '';
	});
	let error: string | null = $state(null);
	let status = $state('');
	let pathError = $state('');
	let busy = $state(false);
	let alerts: Alerts | undefined = $state();

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !ctx.idle()) return;
		busy = true;
		error = null;
		pathError = '';
		status = '';
		reason(`to change where ${ctx.ref} takes its settings from`);
		try {
			info = await withStepUp(() => runAction<ConfigFile>('services.set_config_file', { service: ctx.ref, enabled, path: path.trim() }));
			status = 'Saved. It is used by the next build.';
		} catch (err) {
			if (err instanceof Cancelled) status = 'Cancelled. Nothing was changed.';
			else if (!(err instanceof ApiError)) throw err;
			else if (err.status === 401) await ctx.fail(err);
			else {
				error = mutationMessage(err);
				// The only input a refusal can be about.
				if (err.status === 400 && path.trim()) pathError = error.replace(/^[a-z_.]+:\s*/i, '');
				await tick();
				alerts?.focus();
			}
		} finally {
			reason('');
			busy = false;
		}
	}
</script>

<section aria-labelledby="h-config">
	<h2 id="h-config" tabindex="-1">Config file (serverdock.toml)</h2>
	{#if failed}
		<p class="note">The config file settings could not be loaded. Reload the page to try again.</p>
	{:else if !info}
		<p class="note">Loading…</p>
	{:else}
		<p class="note">A file in the app's repository can set how it runs. Where it names a setting, it wins over the one saved here; for memory, CPUs, copies and time limits the smaller of the two is used; a variable saved here wins.</p>
		<Alerts {error} {status} bind:this={alerts} />
		{#if info.git}
			<form novalidate onsubmit={save} data-hold={busy} oninput={() => (pathError = '')}>
				<div class="switch">
					<label class="chk"><input type="checkbox" role="switch" id="cf-on" bind:checked={enabled} /> <span>Read the file at each build<span aria-hidden="true" class="state">: {enabled ? 'On' : 'Off'}</span></span></label>
				</div>
				<Field id="cf-path" label="File path in the repository" bind:value={path} error={pathError} hint="Leave empty for serverdock.toml in the context folder." />
				<div class="actions"><button type="submit" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : 'Save config file'}</button></div>
			</form>
			{#if info.missing}<p class="warn">The last build found no file at <code>{info.path}</code>, so it used the settings saved here.</p>{/if}
			{#if info.enabled}<p class="hint">The next build looks for <code>{info.read_at}</code>. Without that file, the saved settings are used.</p>{/if}
		{:else}
			<p class="note">This app has no Git source: only a version built from an upload reads a serverdock.toml.</p>
		{/if}
		{#if info.live}
			<div data-testid="config-live">
				{#if info.live.lost}
					<p class="warn">The live version's serverdock.toml can no longer be read. Build again.</p>
				{:else}
					<p>The live version was built with {fromWords(info.live)}, which sets{info.live.keys?.length ? ':' : ' nothing.'}</p>
					<ul>{#each info.live.keys ?? [] as key (key)}<li>{keyLabel(key)} (<code>{key}</code>){info.live_values?.[key] ? `: ${info.live_values[key]}` : ''}</li>{/each}</ul>
					{#each [...loweredLines(info.live), ...notUsedLines(info.live)] as line (line)}<p class="hint">{line}</p>{/each}
					<details>
						<summary>Show the file</summary>
						<!-- svelte-ignore a11y_no_noninteractive_tabindex (a wide file scrolls: the keyboard must reach it) -->
						<pre tabindex="0" role="region" aria-label="serverdock.toml of the live version">{info.text}</pre>
					</details>
				{/if}
			</div>
		{/if}
	{/if}
</section>

<style>
	/* The file's name is one long word at 200% text on a narrow screen. */
	section {
		overflow-wrap: anywhere;
	}
	pre {
		overflow: auto;
		max-height: 24rem;
	}
</style>
