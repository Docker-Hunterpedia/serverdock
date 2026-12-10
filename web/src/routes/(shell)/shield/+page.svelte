<script lang="ts">
	// ShieldDock (plan 0015 P1-4): the host checks and the panel IP allowlist. The page loads on
	// navigation and by Refresh only: no polling and no timer. A new list is on trial for five
	// minutes on the server; the page says until when and offers to keep it.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import Alerts from '../../../lib/Alerts.svelte';
	import Card from '../../../lib/Card.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../lib/ResponsiveTable.svelte';
	import StepUpDialog from '../../../lib/StepUpDialog.svelte';
	import { ApiError, Cancelled, setStepUpHandler, signedOutReason, withStepUp } from '../../../lib/api';
	import { mutationMessage } from '../../../lib/services';
	import {
		DOCS,
		checkState,
		clock,
		confirmAccess,
		disableAccess,
		entriesText,
		getAccess,
		getShield,
		parseEntries,
		safeDocs,
		secondsLeft,
		setAccess,
		setHooksStrict,
		sourceText,
		withCommands,
		type AccessEntry,
		type AccessGet,
		type ShieldStatus
	} from '../../../lib/shield';

	let shield: ShieldStatus | undefined = $state();
	let access: AccessGet | undefined = $state();
	let loadFailed = $state(false);
	let error: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let status = $state('');
	let busy = $state(false);
	let editing = $state(false);
	let text = $state('');
	let fieldError = $state('');
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let stepWhy = '';
	let stepVerb = 'Confirm';
	let ctrl: AbortController | undefined;

	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(stepWhy, stepVerb));
		void load(false);
	});
	onDestroy(() => {
		ctrl?.abort();
		setStepUpHandler(undefined);
	});

	async function say(t: string) {
		error = null;
		links = [];
		status = '';
		await tick();
		status = t;
	}
	async function stop(msg: string, l: { id: string; text: string }[] = []) {
		status = '';
		error = msg;
		links = l;
		await tick();
		alerts?.focus();
	}
	async function fail(e: unknown) {
		if (e instanceof Cancelled) return say('Cancelled. Nothing was changed.');
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		await stop(mutationMessage(e));
	}

	async function load(announce: boolean) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const [s, a] = await Promise.all([getShield(c.signal), getAccess(c.signal)]);
			if (c !== ctrl) return;
			shield = s;
			access = a;
			loadFailed = false;
			if (announce) await say('Updated.');
		} catch (e) {
			if (c !== ctrl) return;
			if (e instanceof DOMException && e.name === 'AbortError') return;
			if (e instanceof ApiError && e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			loadFailed = true;
			await stop('Could not load ShieldDock. ' + (e instanceof ApiError ? mutationMessage(e) : ''));
		}
	}

	const pending = $derived(!!access && access.pending.length > 0);
	const enabled = $derived(!!access && access.active.length > 0);
	const minutesLeft = $derived(Math.ceil(secondsLeft(access?.deadline) / 60));

	function startEdit() {
		text = entriesText(access?.active.length ? access.active : []);
		if (!text && access?.your_address && !access.loopback) text = `${access.your_address} my address`;
		fieldError = '';
		editing = true;
		void tick().then(() => document.getElementById('allow-list')?.focus());
	}
	function addMine() {
		if (!access?.your_address) return;
		const line = `${access.your_address} my address`;
		text = text.trim() ? `${text.trim()}\n${line}` : line;
		void say(`Added your address, ${access.your_address}.`);
	}

	async function save() {
		if (busy) return;
		const parsed = parseEntries(text);
		if (parsed.error) {
			fieldError = parsed.error;
			return stop(parsed.error, [{ id: 'allow-list', text: 'Allowed addresses' }]);
		}
		fieldError = '';
		busy = true;
		stepWhy = 'to change who can reach the panel';
		stepVerb = 'Put on trial';
		try {
			const out = await withStepUp(() => setAccess(parsed.entries));
			editing = false;
			await load(false);
			await say(`The new list is on trial until ${clock(out.deadline)}. Keep it before then, from an address on the list, or the previous list comes back by itself.`);
			await tick();
			document.getElementById('keep')?.focus();
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function keep() {
		if (busy) return;
		if (!access?.allowed_pending) return stop('Keep the new list from an address on it: that proves the list lets you in.');
		busy = true;
		stepWhy = 'to keep the new allowlist';
		stepVerb = 'Keep the list';
		try {
			const out = await withStepUp(() => confirmAccess());
			await load(false);
			await say(`Kept. ${out.active.length} ${out.active.length === 1 ? 'address range' : 'address ranges'} may reach the panel.`);
			await tick();
			document.getElementById('access-title')?.focus();
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function turnOff() {
		if (busy) return;
		busy = true;
		stepWhy = 'to turn the allowlist off';
		stepVerb = 'Turn off';
		try {
			await withStepUp(() => disableAccess());
			editing = false;
			await load(false);
			await say('The allowlist is off: any address can reach the sign-in page.');
			await tick();
			document.getElementById('access-title')?.focus();
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function toggleHooks() {
		if (busy || !access) return;
		const strict = !access.hooks_strict;
		busy = true;
		stepWhy = strict ? 'to make webhooks pass the allowlist too' : 'to let signed webhooks in from any address';
		stepVerb = strict ? 'Turn on' : 'Turn off';
		try {
			const out = await withStepUp(() => setHooksStrict(strict));
			await load(false);
			await say(out.hooks_strict ? 'On: webhooks must also come from an address on the allowlist.' : 'Off: signed webhooks are accepted from any address.');
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	const columns = [
		{ key: 'cidr', label: 'Address range' },
		{ key: 'label', label: 'Label' },
		{ key: 'added', label: 'Added' }
	];
</script>

<svelte:head>
	<title>ShieldDock · ServerDock</title>
</svelte:head>

<StepUpDialog bind:this={stepUp} />

<div class="head">
	<div>
		<PageHeading>ShieldDock</PageHeading>
		<p class="sub">Host security checks and who can reach this panel.</p>
	</div>
	<div class="actions">
		<button type="button" onclick={() => load(true)}>Refresh</button>
	</div>
</div>

<Alerts {error} {links} {status} bind:this={alerts} />

{#snippet cmdText(t: string)}{#each withCommands(t) as p, i (i)}{#if p.code}<code>{p.text}</code>{:else}{p.text}{/if}{/each}{/snippet}

{#if loadFailed && !shield}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load ShieldDock. Use Refresh to try again.</p>
{:else if !shield || !access}
	<p class="note">Loading ShieldDock…</p>
{:else}
	<div class="stack">
		<Card id="host" title="Host checks" testid="host-checks">
			<ul class="rows" role="list">
				{#each shield.checks as c (c.id)}
					{@const w = checkState(c.state)}
					<li data-shield-check={c.id}>
						<span aria-hidden="true">{w.symbol}</span>
						<span>
							{c.title}
							<span class="small">{@render cmdText(c.detail)}</span>
							<span class="small">{sourceText(c)}.{#if safeDocs(c.docs)}{' '}<a href={safeDocs(c.docs)} target="_blank" rel="noopener noreferrer">Read about {c.title.toLowerCase()} (opens GitHub)</a>{/if}</span>
						</span>
						<span class="st">{w.word}</span>
					</li>
				{/each}
			</ul>
			<p class="small more">Some checks need root. Run <code>sudo serverdock doctor</code> on the server, then use Refresh. ServerDock never changes the host from here.</p>
		</Card>

		<Card id="access" title="Panel IP allowlist" testid="panel-access">
			{#if access.unreadable}
				<p class="warn"><span aria-hidden="true">✕</span> <strong>Problem:</strong> the stored allowlist could not be read, so only an SSH tunnel reaches the panel. Reset it on the server with the command below.</p>
			{/if}
			<dl class="kv wide">
				<dt>State</dt>
				<dd data-testid="access-state">{pending ? 'On trial' : enabled ? 'On' : 'Off'}: {pending ? `a new list is in force until ${clock(access.deadline ?? '')}` : enabled ? `${access.active.length} ${access.active.length === 1 ? 'address range' : 'address ranges'} may reach the panel` : 'any address can reach the sign-in page'}.</dd>
				<dt>Your address</dt>
				<dd data-testid="your-address">
					{#if access.your_address}{access.your_address}{:else}<span aria-hidden="true">◌</span> unknown{/if}
					<span class="small">
						{#if access.loopback}You are on loopback (an SSH tunnel), which the list never blocks.
						{:else if access.behind_cdn}This request came through Cloudflare, so ServerDock sees Cloudflare's address, not yours. Reach the panel directly or through an SSH tunnel to set a list.
						{:else if pending}{access.allowed_pending ? 'The new list allows it.' : 'The new list does not allow it.'}
						{:else if enabled}{access.allowed_now ? 'The list allows it.' : 'The list does not allow it.'}{/if}
					</span>
				</dd>
			</dl>

			{#if pending}
				<div class="trial" data-testid="trial">
					<p>
						<strong>On trial until {clock(access.deadline ?? '')}</strong> ({#if minutesLeft <= 0}less than a minute, or already ended; use Refresh{:else}about {minutesLeft} {minutesLeft === 1 ? 'minute' : 'minutes'} left when this page loaded{/if}). If nobody keeps it from an address on the list before then, the previous list comes back by itself, even if this page is closed.
					</p>
					<ul class="plain" role="list">
						{#each access.pending as e (e.cidr)}<li><code>{e.cidr}</code>{e.label ? ` ${e.label}` : ''}</li>{/each}
					</ul>
					<p class="acts"><button type="button" id="keep" class="primary" onclick={keep} aria-disabled={busy || !access.allowed_pending ? 'true' : undefined} aria-describedby={!access.allowed_pending ? 'keep-why' : undefined}>Keep the new list</button></p>
					{#if !access.allowed_pending}<p class="small" id="keep-why">Keep it from an address on the new list: that proves the list lets you in.</p>{/if}
				</div>
			{/if}

			{#if enabled && !editing}
				<ResponsiveTable caption="Allowed address ranges" hideCaption {columns} rows={access.active} rowKey={(r: AccessEntry) => r.cidr} rowLabel={(r: AccessEntry) => r.cidr} empty="No address ranges.">
					{#snippet cell(r: AccessEntry, key: string)}
						{#if key === 'cidr'}<code>{r.cidr}</code>{:else if key === 'label'}{r.label || '—'}{:else}{clock(r.created_at)}{/if}
					{/snippet}
				</ResponsiveTable>
			{/if}

			{#if editing}
				<div class="field">
					<label for="allow-list">Allowed addresses</label>
					<p id="allow-list-hint" class="hint">One per line: an IPv4 or IPv6 address or a range such as 203.0.113.0/24, then an optional label. At most {access.max_entries}. Your own address must be on the list.</p>
					<textarea
						id="allow-list"
						rows="5"
						bind:value={text}
						autocomplete="off"
						autocapitalize="none"
						spellcheck="false"
						aria-describedby={fieldError ? 'allow-list-hint allow-list-error' : 'allow-list-hint'}
						aria-invalid={fieldError ? 'true' : undefined}
					></textarea>
					{#if fieldError}<p id="allow-list-error" class="error"><span aria-hidden="true">▲</span> {fieldError}</p>{/if}
				</div>
				<p class="acts">
					<button type="button" class="primary" onclick={save} aria-disabled={busy ? 'true' : undefined}>Put on trial for {Math.round(access.window_seconds / 60)} minutes</button>
					{#if access.your_address && !access.loopback && !access.behind_cdn}<button type="button" onclick={addMine}>Add my address</button>{/if}
					<button type="button" onclick={() => (editing = false)}>Cancel</button>
				</p>
			{:else if !access.behind_cdn && !access.unreadable}
				<p class="acts">
					<button type="button" onclick={startEdit}>{enabled ? 'Change the list' : 'Set up an allowlist'}</button>
					{#if enabled || pending}<button type="button" onclick={turnOff} aria-disabled={busy ? 'true' : undefined}>Turn off</button>{/if}
				</p>
			{/if}

			<h3 id="hooks-title">Webhooks</h3>
			<dl class="kv wide">
				<dt>Webhooks must also pass the allowlist</dt>
				<dd data-testid="hooks-strict">{access.hooks_strict ? 'On' : 'Off'}</dd>
			</dl>
			<p class="small" id="hooks-hint">Signed webhooks (GitHub, generic) are accepted from any address because their signature is checked. Turn this on to require the allowlist for them too.{#if !enabled && !pending} It has no effect while the allowlist is off.{/if}</p>
			<p class="acts"><button type="button" onclick={toggleHooks} aria-disabled={busy ? 'true' : undefined} aria-describedby="hooks-hint" data-testid="hooks-toggle">{access.hooks_strict ? 'Turn off for webhooks' : 'Turn on for webhooks'}</button></p>

			<details class="reset">
				<summary>Locked out? Reset the list from the server</summary>
				<p>Over SSH on the server, run:</p>
				<p><code data-testid="reset-command">{access.reset_command}</code></p>
				<p class="small">Apps keep running: the server does not need stopping. An SSH tunnel to the panel (loopback) is never blocked either.</p>
			</details>
			<p class="small more"><a href={DOCS + '#panel-ip-allowlist'} target="_blank" rel="noopener noreferrer">Read about the panel IP allowlist (opens GitHub)</a></p>
		</Card>
	</div>
{/if}

<style>
	.more {
		margin: 0.75rem 0 0;
	}
	.warn {
		margin: 0 0 0.75rem;
	}
	h3 {
		margin: 1.25rem 0 0.5rem;
		font-size: 1rem;
	}
	.trial {
		border: 2px solid var(--text);
		border-radius: 0.5625rem;
		padding: 0.75rem 1rem;
		margin: 1rem 0;
	}
	.trial p {
		margin: 0 0 0.5rem;
	}
	.plain {
		list-style: none;
		margin: 0 0 0.5rem;
		padding: 0;
	}
	textarea {
		display: block;
		width: 100%;
		min-height: calc(var(--target) * 2);
		padding: 0.5rem 0.75rem;
		font: inherit;
		font-family: var(--mono);
		font-size: 0.9375rem;
		color: var(--text);
		background: var(--surface);
		border: 1px solid var(--field);
		border-radius: 0.5625rem;
	}
	textarea[aria-invalid='true'] {
		border: 2px solid var(--text);
	}
	.reset {
		margin-top: 1rem;
	}
	.reset summary {
		cursor: pointer;
		font-weight: 600;
		min-height: var(--target);
		display: flex;
		align-items: center;
	}
	.reset p {
		margin: 0.5rem 0;
	}
	.reset code {
		word-break: normal;
		overflow-wrap: anywhere;
	}
	.kv {
		margin-bottom: 0.5rem;
	}
</style>
