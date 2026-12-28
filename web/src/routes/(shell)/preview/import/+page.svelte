<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import Card from '../../../../lib/Card.svelte';
	import Field from '../../../../lib/Field.svelte';
	import Head from '../../../../lib/preview/import/Head.svelte';
	import Note from '../../../../lib/preview/import/Note.svelte';
	import { move, product, save, version } from '../../../../lib/preview/import/move.svelte';

	const FROM = [
		['dokploy', 'Dokploy', 'Projects, apps, databases and domains.'],
		['coolify', 'Coolify', 'Projects, apps, databases and domains.'],
		['serverdock', 'Another ServerDock', 'Everything it runs.'],
		['compose', 'A Compose file', 'One project from the file you have.']
	] as const;

	let source = $state<(typeof FROM)[number][0]>(move.from);
	$effect(() => {
		source = move.from;
	});
	// Only what runs on this server can be "found" on it.
	const found = 'dokploy';
	function pickWhere(w: 'here' | 'other') {
		move.where = w;
		result = '';
		if (w === 'here') pickFrom(found);
		save();
	}
	function pickFrom(f: (typeof FROM)[number][0]) {
		source = f;
		result = '';
		if (f !== 'compose') move.from = f;
		save();
	}

	type Result = '' | 'checking' | 'ok' | 'unreachable' | 'refused' | 'readonly' | 'off';
	let result = $state<Result>('');
	let address = $state('');
	let key = $state('');
	let addressError = $state('');
	let keyError = $state('');
	/** The example answer the preview gives: chosen by the links in the line at the top. */
	const answer = $derived((page.url.searchParams.get('answer') ?? 'ok') as Result);
	let timer: ReturnType<typeof setTimeout> | undefined;
	function check(e: SubmitEvent) {
		e.preventDefault();
		addressError = address.trim() ? '' : `Enter the address of your ${product()}, for example https://panel.example.com.`;
		keyError = key.trim() ? '' : 'Paste the API key.';
		if (addressError || keyError) return void document.getElementById(addressError ? 'address' : 'key')?.focus();
		result = 'checking';
		clearTimeout(timer);
		timer = setTimeout(() => (result = answer), 700);
	}

	const KEY_HELP = {
		dokploy: 'Make it in Dokploy under your profile’s API keys, as an owner or administrator. Choose full access.',
		coolify: 'Switch the API on in Coolify, then have a team administrator make a key with “read” and “read:sensitive”.',
		serverdock: 'Make it in the other ServerDock under Settings, Security, API tokens, as the owner.'
	};
</script>

<svelte:head><title>Move to ServerDock · ServerDock</title></svelte:head>

<Head title="Move to ServerDock" sub="Bring your apps over one at a time. Nothing changes until you say so.">
	{#snippet links()}
		<a href="/preview/import?where=other&answer=unreachable">No answer</a>
		<a href="/preview/import?where=other&answer=refused">Wrong key</a>
		<a href="/preview/import?where=other&answer=readonly">Read-only key</a>
		<a href="/preview/import?where=other&from=coolify&answer=off">API off</a>
		<a href="/preview/import?where=other&answer=ok">Success</a>
	{/snippet}
</Head>

<fieldset>
	<legend>Where is it running?</legend>
	<div class="choices two">
		<label class="choice">
			<input type="radio" name="where" checked={move.where === 'here'} onchange={() => pickWhere('here')} />
			<span><b>This server</b><small>Dokploy 0.32 was found on this server. It keeps running.</small></span>
		</label>
		<label class="choice">
			<input type="radio" name="where" checked={move.where === 'other'} onchange={() => pickWhere('other')} />
			<span><b>Another server</b><small>Read over its address with an API key. The old server is not changed.</small></span>
		</label>
	</div>
</fieldset>

{#if move.where === 'other'}
	<fieldset>
		<legend>What are you moving from?</legend>
		<div class="choices four">
			{#each FROM as [id, label, text] (id)}
				<label class="choice">
					<input type="radio" name="from" checked={source === id} onchange={() => pickFrom(id)} />
					<span><b>{label}</b><small>{text}</small></span>
				</label>
			{/each}
		</div>
	</fieldset>
{/if}

{#if move.where === 'here'}
	<div class="go">
		<a class="primary" href="/preview/import/check?where=here&from=dokploy">Look at this server</a>
		<p>Looking only reads. {product()} {version()} keeps ports 80 and 443, and your apps keep serving.</p>
	</div>
{:else if source === 'compose'}
	<div class="go">
		<a class="primary" href="/compose">Open Compose</a>
		<p>A Compose file is added as a new project. ServerDock checks it first and says what it cannot run.</p>
	</div>
{:else}
	<div class="connect">
		<Card id="connect" title="Connect to {product()}">
			<form onsubmit={check} novalidate>
				<Field id="address" label="Address" bind:value={address} error={addressError} hint="The address you open {product()} at, for example https://panel.example.com." />
				<Field id="key" label="API key" type="password" bind:value={key} error={keyError} noManager hint={KEY_HELP[move.from]} />
				<p class="hint">A key with full access is needed because variables are included, and they contain passwords and keys.</p>
				<div class="actions">
					<button type="submit" class={result === 'ok' ? '' : 'primary'} aria-disabled={result === 'checking' ? 'true' : undefined}>{result === 'checking' ? 'Checking…' : 'Check connection'}</button>
					{#if result === 'ok'}<button type="button" class="primary" onclick={() => goto('/preview/import/check?where=other')}>Look at it</button>{/if}
				</div>
			</form>
			<div role="status">
				{#if result === 'ok'}
					<Note tone="ok" title="Connected: {product()} {version()}">7 projects found. Nothing was changed.</Note>
				{:else if result === 'unreachable'}
					<Note tone="error" title="No answer from that address">Check the address and that this server can reach it. Nothing was changed.</Note>
				{:else if result === 'refused'}
					<Note tone="error" title="The key was not accepted">Copy the whole key, or make a new one. Nothing was changed.</Note>
				{:else if result === 'readonly'}
					<Note tone="error" title="This key cannot read variables">{product()} hides secrets from it, so apps would arrive without their passwords. Make a key with full access and check again.</Note>
				{:else if result === 'off'}
					<Note tone="error" title="The API is switched off">Switch it on in {product()}’s settings, then check again. Nothing was changed.</Note>
				{/if}
			</div>
		</Card>
	</div>
{/if}

<style>
	fieldset {
		margin: 0 0 1.25rem;
		padding: 0;
		border: 0;
		min-width: 0;
		background: none;
	}
	legend {
		margin: 0 0 0.5rem;
		padding: 0;
		font-weight: 600;
	}
	.choices {
		display: grid;
		gap: 0.75rem;
	}
	.two {
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 20rem), 1fr));
	}
	.four {
		grid-template-columns: repeat(4, minmax(0, 1fr));
	}
	@media (max-width: 80rem) {
		.four {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}
	@media (max-width: 40rem) {
		.four {
			grid-template-columns: minmax(0, 1fr);
		}
	}
	.choice {
		display: flex;
		gap: 0.75rem;
		align-items: flex-start;
		padding: 0.875rem 1rem;
		border: 1px solid var(--line-2);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.choice:has(input:checked) {
		border-color: var(--text);
		background: var(--surface-soft);
	}
	input {
		margin: 0.25rem 0 0;
		accent-color: var(--accent);
	}
	b {
		display: block;
	}
	small {
		display: block;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.go {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.75rem 1.25rem;
	}
	.go p {
		margin: 0;
		color: var(--muted);
		flex: 1 1 18rem;
	}
	.connect {
		max-width: 40rem;
	}
	.connect :global([role='status'] > *) {
		margin: 1rem 0 0;
	}
</style>
