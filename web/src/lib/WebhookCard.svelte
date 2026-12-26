<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// The service's build webhook (webhooks.*). Creating or replacing one needs a fresh two-factor code (the step-up
	// dialog) and returns the signing secret once: it is held in this component only until the user hides it or leaves
	// the page, and is never stored or logged. The server never returns it again.
	import { onDestroy, onMount, tick } from 'svelte';
	import { Cancelled, runAction, withStepUp } from './api';
	import { webhookUrl, type WebhookCreated, type WebhookInfo } from './builds';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import { copyText } from './copy';
	import { holdWhile } from './leave';
	import { loadErrorMessage } from './services';
	import type { ServiceCtx } from './servicectx.svelte';
	import { absolute } from './time';

	/** The page owns the step-up dialog (one handler per page); `step` tells it what the code is for. */
	let { ctx, step }: { ctx: ServiceCtx; step: (why: string, verb: string) => void } = $props();

	let info: WebhookInfo | undefined = $state();
	let loadError: string | null = $state(null);
	let secret: string | null = $state(null);
	/** Whose deliveries the next webhook accepts; the saved one's until the user picks another. */
	let provider = $state('generic');
	const NAMES: Record<string, string> = { generic: 'Your own signed calls', gitlab: 'GitLab', gitea: 'Gitea or Forgejo', bitbucket: 'Bitbucket Cloud' };
	const SETUP: Record<string, string> = {
		gitlab: 'In the project, Settings, Webhooks: paste the URL, put the secret in Secret token, and choose Push events. It needs GitLab 17.4 or newer, which sends the Idempotency-Key header.',
		gitea: 'In the repository, Settings, Webhooks: add a Gitea (or Forgejo) webhook with the URL and the secret, content type application/json, push events.',
		bitbucket: 'In the repository, Repository settings, Webhooks: add the URL with the secret and the Repository push trigger.'
	};
	let busy = $state(false);
	let making = false;
	holdWhile(
		() => making,
		() => ctx.say('Wait for the webhook: its secret is shown once.')
	);
	let confirmDialog: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const ref = ctx.ref;
		try {
			const out = await runAction<WebhookInfo>('webhooks.get', { service: ref }, c.signal);
			if (c !== ctrl || ctx.ref !== ref) return;
			info = out;
			provider = out.provider ?? 'generic';
			loadError = null;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => {
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
		secret = null;
	});

	async function create() {
		if (busy) return;
		const ref = ctx.ref;
		const replacing = !!info?.exists;
		if (replacing) {
			const ok = await confirmDialog?.ask({
				title: `Replace the webhook of ${ref}?`,
				lines: ['The current URL and secret stop working at once. Every sender that uses them must be given the new secret.', 'This needs a fresh two-factor code.'],
				confirm: 'Replace webhook',
				danger: true
			});
			if (!ok) return;
		}
		step(`to ${replacing ? 'replace' : 'create'} the webhook of ${ref}`, 'Create webhook');
		busy = making = true;
		ctx.say(replacing ? 'Replacing the webhook…' : 'Creating the webhook…');
		try {
			const out = await withStepUp(() => runAction<WebhookCreated>('webhooks.create', { service: ref, provider }));
			making = false;
			if (ctx.ref !== ref) return;
			secret = out.secret;
			info = { service: out.service, exists: out.exists, provider: out.provider, path: out.path, created_at: out.created_at, last_used_at: out.last_used_at };
			ctx.say(`Webhook ${replacing ? 'replaced' : 'created'}. The secret is shown once below: copy it now.`);
			await tick();
			document.getElementById('wh-secret-h')?.focus();
		} catch (e) {
			if (e instanceof Cancelled) ctx.say('Cancelled. The webhook was not changed.');
			else if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			busy = making = false;
		}
	}

	async function remove() {
		if (busy) return;
		const ref = ctx.ref;
		const ok = await confirmDialog?.ask({
			title: `Delete the webhook of ${ref}?`,
			lines: ['Its URL stops working at once. A sender that still calls it gets a refusal and nothing is built.'],
			confirm: 'Delete webhook',
			danger: true
		});
		if (!ok) {
			ctx.say(`Cancelled. The webhook of ${ref} was not deleted.`);
			return;
		}
		busy = true;
		ctx.say('Deleting the webhook…');
		try {
			await runAction('webhooks.delete', { service: ref });
			if (ctx.ref !== ref) return;
			secret = null;
			info = { service: ref, exists: false };
			ctx.say('Webhook deleted.');
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			busy = false;
		}
	}

	async function copy() {
		if (secret) ctx.say((await copyText(secret)) ? 'Secret copied.' : 'Could not copy. Select the secret and copy it yourself.');
	}
	async function hide() {
		secret = null;
		ctx.say('Secret hidden. It cannot be shown again: replace the webhook for a new one.');
	}
</script>

<ConfirmDialog bind:this={confirmDialog} />

<Card landmark={false} id="c-webhook" title="Webhook" testid="card-webhook">
	{#if loadError}
		<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the webhook. {loadError}</p>
		<p><button type="button" onclick={() => void load()}>Try again</button></p>
	{:else if !info}
		<p class="note">Loading the webhook…</p>
	{:else}
		{#if info.exists && info.path}
			<dl class="kv wide">
				<dt>Status</dt>
				<dd><span aria-hidden="true">●</span> Set up</dd>
				<dt>Accepts</dt>
				<dd data-testid="webhook-provider">{NAMES[info.provider ?? 'generic']}</dd>
				<dt>URL</dt>
				<dd><code data-testid="webhook-url">{webhookUrl(info.path)}</code></dd>
				<dt>Created</dt>
				<dd>{absolute(info.created_at)}</dd>
				<dt>Last used</dt>
				<dd data-testid="webhook-last-used">{info.last_used_at ? absolute(info.last_used_at) : 'Never used'}</dd>
			</dl>
			<h3 class="sub">How to call it</h3>
			{#if info.provider && info.provider !== 'generic'}
				<p class="hint">{SETUP[info.provider]} A push to the source's branch builds it; <code>[skip ci]</code> in the commit message builds nothing.</p>
			{:else}
			<p class="hint">Send a POST with Content-Type <code>application/json</code>. The body may be empty or <code>{'{"commit":"<40 hex characters>"}'}</code> to build one commit; without it the branch's newest commit is built. Sign every call with the secret:</p>
			<ul class="how">
				<li><code>X-ServerDock-Timestamp</code>: the time in unix seconds, within 5 minutes of now.</li>
				<li><code>X-ServerDock-Delivery</code>: a unique id of 8 to 64 characters for this call.</li>
				<li><code>X-ServerDock-Signature</code>: <code>sha256=</code> followed by the hex of HMAC-SHA256 with the secret over <code>timestamp + "." + delivery + "." + body</code>.</li>
			</ul>
			{/if}
		{:else}
			<p>No webhook yet. A webhook lets your git host, a CI job or another tool start a build.</p>
			<p class="hint">Creating one needs a fresh two-factor code. The secret is shown once.</p>
		{/if}

		{#if secret}
			<section class="secret" aria-labelledby="wh-secret-h" data-testid="webhook-secret">
				<h3 id="wh-secret-h" tabindex="-1">Signing secret</h3>
				<p class="strong"><StatusIcon name="warn" /> You will not see this again. Copy it into the sender now; to get a new one, replace the webhook.</p>
				<p><code class="secret-text">{secret}</code></p>
				<div class="actions">
					<button type="button" onclick={copy}>Copy secret</button>
					<button type="button" onclick={hide}>I have saved it, hide it</button>
				</div>
			</section>
		{/if}

		<div class="field">
			<label for="wh-provider">Who calls it</label>
			<select id="wh-provider" bind:value={provider} aria-describedby="wh-provider-hint">
				{#each Object.entries(NAMES) as [value, name] (value)}<option {value}>{name}</option>{/each}
			</select>
			<p id="wh-provider-hint" class="hint">A change takes effect when you {info.exists ? 'replace' : 'create'} the webhook.</p>
		</div>

		<div class="actions">
			<button type="button" class={info.exists ? '' : 'primary'} onclick={create} aria-disabled={busy ? 'true' : undefined}>{info.exists ? 'Replace webhook' : 'Create webhook'}</button>
			{#if info.exists}<button type="button" onclick={remove} aria-disabled={busy ? 'true' : undefined}>Delete webhook</button>{/if}
		</div>
	{/if}
</Card>

<style>
	.sub {
		margin: 1rem 0 0.25rem;
		font-size: 1rem;
	}
	.how {
		margin: 0 0 0.5rem;
		padding-left: 1.25rem;
		overflow-wrap: anywhere;
	}
	select {
		min-height: var(--target);
		max-width: 100%;
	}
	.secret {
		margin: 1rem 0 0;
		padding: 0.75rem 1rem;
		border: 2px solid var(--text);
		border-radius: 0.625rem;
	}
	.secret h3 {
		margin: 0 0 0.5rem;
		font-size: 1rem;
	}
	.secret h3:focus {
		outline: none;
	}
	.secret-text {
		overflow-wrap: anywhere;
		user-select: all;
	}
	.strong {
		font-weight: 600;
	}
</style>
