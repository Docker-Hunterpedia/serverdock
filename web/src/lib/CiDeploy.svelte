<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// Service > Builds, "Build in GitHub Actions" (plan 0045 F): the steps in order, the deploy hook's state and the
	// way back. Every step says in words what to do; copying and downloading are only a help. The hook's secret is
	// returned once: it is held in this component only, and the page is not left before it is marked as saved.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { Cancelled, runAction, withStepUp } from './api';
	import { webhookUrl } from './builds';
	import Card from './Card.svelte';
	import type { ImageHook, ImageHookCreated, Workflow } from './ci';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import { copyText } from './copy';
	import Field from './Field.svelte';
	import { holdWhile } from './leave';
	import OnceSecret from './OnceSecret.svelte';
	import { loadErrorMessage } from './services';
	import type { ServiceCtx } from './servicectx.svelte';
	import { absolute } from './time';

	type Props = {
		ctx: ServiceCtx;
		/** The button opened the steps: the card takes the focus. Not when the page shows them by itself. */
		focus: boolean;
		/** What the page already read. */
		initial?: ImageHook;
		/** The page owns the step-up dialog; this tells it what the code is for. */
		step: (why: string, verb: string) => void;
		/** The hook was made or deleted. */
		onhook: (exists: boolean) => void;
		/** Close the steps; `build`: go on to building here. */
		onclose: (build: boolean) => void;
	};
	let { ctx, focus, initial, step, onhook, onclose }: Props = $props();

	const svc = $derived(ctx.service!);
	const remote = $derived(!!svc.server && svc.server !== 'local');

	let info: ImageHook | undefined = $state(untrack(() => initial));
	let loadError: string | null = $state(null);
	let secret: string | null = $state(null);
	/** The button whose "Copied" is shown; the status line says it once. */
	let copied = $state('');
	let imageError: string | undefined = $state();
	let busy = $state(false);
	let making = false;
	holdWhile(
		() => making,
		() => ctx.say('Wait for the hook: its secret is shown once.')
	);
	let image = $state('');
	let branch = $state(untrack(() => ctx.service?.git?.branch ?? 'main'));
	let dockerfile = $state(untrack(() => ctx.service?.git?.dockerfile ?? 'Dockerfile'));
	let context = $state(untrack(() => ctx.service?.git?.context_dir || '.'));
	let arch = $state('');
	let branchError: string | undefined = $state();
	let archError: string | undefined = $state();
	let written: (Workflow & { branch: string; from: string }) | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	const STALE = 'What to build changed: write the workflow again.';
	/** The workflow pushes to GitHub's registry, so the app has to deploy from there. */
	const imageReady = $derived(!!info && !svc.git && info.repository.startsWith('ghcr.io/'));

	export async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const ref = ctx.ref;
		try {
			const out = await runAction<ImageHook>('image_hooks.get', { service: ref }, c.signal);
			if (c !== ctrl || ctx.ref !== ref) return;
			info = out;
			loadError = null;
			onhook(out.exists);
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	onMount(() => {
		void load();
		if (untrack(() => focus)) void tick().then(() => document.getElementById('c-ci-title')?.focus());
	});
	onDestroy(() => {
		ctrl?.abort();
		secret = null;
	});

	/** One change at a time: what it says while it runs, and an honest word when it was cancelled or refused. */
	async function change(saying: string, fn: (ref: string) => Promise<void>) {
		if (busy) return;
		const ref = ctx.ref;
		busy = true;
		ctx.say(saying);
		try {
			await fn(ref);
		} catch (e) {
			if (e instanceof Cancelled) ctx.say('Cancelled. Nothing was changed.');
			else if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			busy = false;
		}
	}

	async function saveImage(e: Event) {
		e.preventDefault();
		const name = image.trim();
		// The registry refuses capitals in the name; a tag may have them.
		const repository = name.split('@')[0].replace(/:[^/:]*$/, '');
		imageError =
			!name.startsWith('ghcr.io/') || repository !== repository.toLowerCase()
				? 'Enter an image that begins with ghcr.io/, with its name in lowercase, for example ghcr.io/owner/app:latest.'
				: undefined;
		if (imageError) {
			ctx.say('The image was not saved. Check the marked field.');
			await tick();
			document.getElementById('ci-image')?.focus();
			return;
		}
		step(`to change the image of ${ctx.ref}`, 'Save image');
		await change('Saving the image…', async (ref) => {
			await withStepUp(() => runAction('services.set_source', { service: ref, image_ref: name }));
			if (ctx.ref !== ref) return;
			await ctx.load(false);
			await load();
			ctx.say(`Image saved. ${ref} now deploys ${name}. The first run on GitHub makes this image; do not deploy before it.`);
			// The form is gone: the focus stays in its step.
			await focusOn('ci-step1');
		});
	}

	async function focusOn(id: string) {
		await tick();
		document.getElementById(id)?.focus();
	}

	async function create() {
		const replacing = !!info?.exists;
		if (replacing) {
			const ok = await confirmDialog?.ask({
				title: `Replace the deploy hook of ${ctx.ref}?`,
				lines: ['The current address and secret stop working at once. Both secrets in GitHub have to be changed to the new ones.', 'This needs a fresh two-factor code.'],
				confirm: 'Replace hook',
				danger: true
			});
			if (!ok) return;
		}
		step(`to ${replacing ? 'replace' : 'make'} the deploy hook of ${ctx.ref}`, replacing ? 'Replace hook' : 'Make hook');
		await change(replacing ? 'Replacing the hook…' : 'Making the hook…', async (ref) => {
			making = true;
			const out = await withStepUp(() => runAction<ImageHookCreated>('image_hooks.create', { service: ref })).finally(() => (making = false));
			if (ctx.ref !== ref) return;
			const { secret: s, ...rest } = out;
			secret = s;
			info = rest;
			onhook(true);
			ctx.say(`Hook ${replacing ? 'replaced' : 'made'}. The secret is shown once, in step 2: save it now.`);
			await tick();
			document.getElementById('ci-secret-h')?.focus();
		});
	}

	async function remove(build: boolean) {
		if (busy) return;
		if (info?.exists) {
			const ok = await confirmDialog?.ask({
				title: build ? `Build ${ctx.ref} here again?` : `Delete the deploy hook of ${ctx.ref}?`,
				lines: [
					'The deploy hook is deleted: its address stops working at once, and so does a deploy it queued that has not started. The version that is live keeps running.',
					'ServerDock changes nothing on GitHub. Delete the workflow file there, or every push still builds and is then refused.',
					...(build ? ['Next, name the git repository to build from. Until you save it, the app keeps deploying its image.'] : [])
				],
				confirm: build ? 'Delete hook and go on' : 'Delete hook',
				danger: true
			});
			if (!ok) {
				ctx.say('Cancelled. The deploy hook was not deleted.');
				return;
			}
		}
		await change(info?.exists ? 'Deleting the hook…' : 'Closing the steps…', async (ref) => {
			if (info?.exists) {
				const out = await runAction<ImageHook>('image_hooks.delete', { service: ref });
				if (ctx.ref !== ref) return;
				secret = null;
				info = out;
				written = undefined;
				onhook(false);
				ctx.say('Deploy hook deleted.');
			} else ctx.say('Steps closed.');
			onclose(build);
		});
	}

	/** What the written file was made from: after a change it is not shown any more. */
	const inputs = () => JSON.stringify([branch.trim(), dockerfile.trim(), context.trim(), arch]);
	const file = $derived(written?.from === inputs() ? written : undefined);
	const stale = $derived(!!written && !file);

	async function write(e: Event) {
		e.preventDefault();
		if (!imageReady) {
			ctx.say('First do step 1.');
			return;
		}
		branchError = branch.trim() ? undefined : 'Enter the branch whose pushes deploy.';
		archError = remote && !arch ? "Choose the processor of the app's server." : undefined;
		if (branchError || archError) {
			ctx.say('The workflow was not written. Check the marked fields.');
			await tick();
			document.getElementById(branchError ? 'ci-branch' : 'ci-arch')?.focus();
			return;
		}
		const input = { service: ctx.ref, branch: branch.trim(), dockerfile: dockerfile.trim(), context: context.trim(), arch };
		const from = inputs();
		await change('Writing the workflow…', async (ref) => {
			const out = await runAction<Workflow>('ci.workflow', input);
			if (ctx.ref !== ref) return;
			written = { ...out, branch: input.branch, from };
			info = out;
			ctx.say('Workflow written. Go on with step 4.');
		});
	}

	async function copy(text: string, what: string) {
		const ok = await copyText(text);
		copied = ok ? what : '';
		ctx.say(ok ? `${what} copied.` : 'Could not copy. Select the text and copy it yourself.');
	}
	function download(w: Workflow) {
		const url = URL.createObjectURL(new Blob([w.workflow], { type: 'text/yaml' }));
		const a = document.createElement('a');
		a.href = url;
		a.download = w.file.slice(w.file.lastIndexOf('/') + 1);
		a.click();
		setTimeout(() => URL.revokeObjectURL(url), 1000);
		copied = 'Download';
		ctx.say('Download started.');
	}
</script>

<ConfirmDialog bind:this={confirmDialog} />

<Card landmark={false} id="c-ci" title="Build in GitHub Actions" subpage testid="card-ci">
	<p>GitHub builds the image and asks ServerDock to deploy it, so this server builds nothing. Do the steps in this order.</p>
	{#if svc.git?.method === 'railpack'}
		<p class="warn" data-testid="ci-needs-dockerfile"><StatusIcon name="warn" /> This way needs a Dockerfile in the repository: the workflow builds with it, not with Railpack.</p>
	{/if}
	<!-- A failed read keeps what is here: the secret on screen is not shown again. -->
	{#if loadError}
		<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the deploy hook. {loadError}{#if info}{' '}What is below may be out of date.{/if}</p>
		<p><button type="button" onclick={() => void load()}>Try again</button></p>
	{/if}
	{#if !info}
		{#if !loadError}<p class="note">Loading the deploy hook…</p>{/if}
	{:else}
		<dl class="kv wide" data-testid="ci-hook">
			<dt>Deploy hook</dt>
			<dd><span aria-hidden="true">{info.exists ? '●' : '○'}</span> {info.exists ? 'Set up' : 'Not set up'}</dd>
			{#if info.exists}
				<dt>Made</dt>
				<dd>{absolute(info.created_at)}</dd>
				<dt>Last signed request</dt>
				<dd data-testid="ci-last">{info.last_used_at ? absolute(info.last_used_at) : 'None yet'}</dd>
				<dt>Refused</dt>
				<dd data-testid="ci-refused">{#if info.refused_at}<StatusIcon name="error" /> {absolute(info.refused_at)}: {info.refusal}{:else}None listed{/if}</dd>
			{/if}
		</dl>
		{#if info.exists}<p class="hint">A request turned away for its secret, its time or its form is not listed here. Refresh reads this again.</p>{/if}

		<ol class="steps" role="list">
			<li>
				<h3 id="ci-step1" tabindex="-1">1. Name the image on GitHub's registry</h3>
				{#if !info.registry_credential}
					<p data-testid="ci-private">A private package also needs a credential for ghcr.io, saved in <a href="/settings/registries">Settings, Registries</a>.</p>
				{/if}
				{#if imageReady}
					<p data-testid="ci-image-done"><span aria-hidden="true">●</span> Done. The app deploys from <code>{info.repository}</code>.</p>
				{:else}
					<form onsubmit={saveImage} novalidate data-hold={busy}>
						<Field id="ci-image" label="Image" hint="ghcr.io/<owner>/<name>:latest, in lowercase." error={imageError} bind:value={image} />
						{#if svc.git}<p class="hint">Saving the image stops building from git here. The version that is live keeps running.</p>{/if}
						<div class="actions"><button type="submit" aria-disabled={busy ? 'true' : undefined}>Save image</button></div>
					</form>
				{/if}
			</li>
			<li>
				<h3 id="ci-step2" tabindex="-1">2. Make the deploy hook</h3>
				<p>The hook is the address GitHub calls, with a secret that signs the call. Making it needs a fresh two-factor code.</p>
				{#if !imageReady}<p class="hint" id="ci-hook-why">First do step 1.</p>{/if}
				<div class="actions">
					<button type="button" class={info.exists || !imageReady ? '' : 'primary'} onclick={() => (imageReady ? void create() : ctx.say('First do step 1.'))} aria-disabled={busy || !imageReady ? 'true' : undefined} aria-describedby={imageReady ? undefined : 'ci-hook-why'}>{info.exists ? 'Replace hook' : 'Make hook'}</button>
				</div>
				{#if secret}
					{#key secret}
						<OnceSecret {secret} id="ci-secret" title="Hook secret" level={4} testid="ci-secret" say={(m) => ctx.say(m)} onhide={() => ((secret = null), ctx.say('Secret hidden. It cannot be shown again.'), void focusOn('ci-step2'))}>
							Save it now, for step 5; to get a new one, replace the hook.
						</OnceSecret>
					{/key}
				{/if}
			</li>
			<li>
				<h3>3. Say what to build</h3>
				<form onsubmit={write} novalidate data-hold={busy}>
					<Field id="ci-branch" label="Branch" hint="A push to this branch builds and deploys." error={branchError} bind:value={branch} />
					<Field id="ci-context" label="Folder to build" hint="A folder in the repository; . is the whole repository." bind:value={context} />
					<Field id="ci-dockerfile" label="Dockerfile" hint="Its path inside that folder." bind:value={dockerfile} />
					<div class="field">
						<label for="ci-arch">Processor of the app's server</label>
						<select id="ci-arch" bind:value={arch} aria-invalid={archError ? 'true' : undefined} aria-describedby={archError ? 'ci-arch-error' : undefined}>
							<option value="">{remote ? 'Choose one' : "This server's"}</option>
							<option value="amd64">amd64 (x86-64)</option>
							<option value="arm64">arm64</option>
						</select>
						{#if archError}<p id="ci-arch-error" class="error">{archError}</p>{/if}
					</div>
					{#if !imageReady}<p class="hint" id="ci-write-why">First do step 1.</p>{/if}
					<div class="actions"><button type="submit" aria-disabled={busy || !imageReady ? 'true' : undefined} aria-describedby={imageReady ? undefined : 'ci-write-why'}>Write the workflow</button></div>
				</form>
			</li>
			<li>
				<h3>4. Make the GitHub environment and limit it to the branch</h3>
				{#if file}
					<p>In the repository on GitHub, open Settings, then Environments, and make a new environment named <code class="long">{file.environment}</code>. Under "Deployment branches and tags" choose "Selected branches and tags" and add the branch <code class="long">{file.branch}</code>. Do this before the first run.</p>
				{:else}
					<p class="hint">{stale ? STALE : 'Step 3 names the environment.'}</p>
				{/if}
			</li>
			<li>
				<h3>5. Add the two secrets</h3>
				{#if file}
					<p>In that environment, add two environment secrets.</p>
					<dl class="secrets">
						<dt>Name <code class="long">{file.secrets[0]}</code></dt>
						<dd>
							{#if info.path}Value <code class="long" data-testid="ci-url">{webhookUrl(info.path)}</code>
								<button type="button" onclick={() => void copy(webhookUrl(info!.path!), 'Address')}>Copy address</button>{#if copied === 'Address'}{' '}<span aria-hidden="true">Copied</span>{/if}
							{:else}Value: the hook's address. Make the hook in step 2.{/if}
						</dd>
						<dt>Name <code class="long">{file.secrets[1]}</code></dt>
						<dd>Value: the hook secret of step 2. It is shown only when the hook is made or replaced.</dd>
					</dl>
					<p class="hint">GitHub must reach that address from the internet, with a certificate it trusts.</p>
				{:else}
					<p class="hint">{stale ? STALE : 'Their names and values follow from step 3.'}</p>
				{/if}
				{#if file}
					<h4>What ServerDock cannot check</h4>
					<ul class="warnings">
						{#each file.warnings as w (w)}<li>{w}</li>{/each}
					</ul>
				{/if}
			</li>
			<li>
				<h3>6. Save the workflow file</h3>
				{#if file}
					<p>Save the text below as <code class="long" data-testid="ci-file">{file.file}</code> in the repository, then commit and push it to <code class="long">{file.branch}</code>. It holds no secret.</p>
					<!-- svelte-ignore a11y_no_noninteractive_tabindex (a region that scrolls must be reachable by keyboard) -->
					<pre tabindex="0" role="region" aria-label="Workflow file">{file.workflow}</pre>
					<div class="actions">
						<button type="button" onclick={() => download(file!)}>Download the file</button>
						{#if copied === 'Download'}<span aria-hidden="true">Download started</span>{/if}
						<button type="button" onclick={() => void copy(file!.workflow, 'Workflow')}>Copy the text</button>
						{#if copied === 'Workflow'}<span aria-hidden="true">Copied</span>{/if}
					</div>
				{:else}
					<p class="hint">{stale ? STALE : 'Step 3 writes the file.'}</p>
				{/if}
			</li>
		</ol>

		<div class="actions">
			{#if !svc.git}<button type="button" onclick={() => void remove(true)} aria-disabled={busy ? 'true' : undefined}>Build here instead</button>{/if}
			{#if info.exists}
				<button type="button" onclick={() => void remove(false)} aria-disabled={busy ? 'true' : undefined}>Delete hook</button>
			{:else}
				<button type="button" onclick={() => void remove(false)}>Close the steps</button>
			{/if}
		</div>
	{/if}
</Card>

<style>
	.steps {
		list-style: none;
		margin: 1rem 0;
		padding: 0;
	}
	.steps li {
		padding: 0.75rem 0;
		border-top: 1px solid var(--line-2);
		overflow-wrap: anywhere;
	}
	h3,
	h4 {
		margin: 0 0 0.5rem;
		font-size: 1rem;
	}
	h3:focus {
		outline: none;
	}
	select {
		min-height: var(--target);
		max-width: 100%;
	}
	.secrets dd {
		margin: 0.25rem 0 0.75rem 1.25rem;
	}
	.long {
		overflow-wrap: anywhere;
		word-break: break-all;
	}
	.error {
		font-weight: 600;
	}
	pre {
		max-height: 20rem;
		overflow: auto;
		padding: 0.75rem;
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		font-size: 0.8125rem;
	}
	.warnings {
		padding-left: 1.25rem;
		overflow-wrap: anywhere;
	}
	@media (max-width: 25rem) {
		.kv.wide {
			grid-template-columns: minmax(0, 1fr);
			gap: 0.25rem;
		}
	}
</style>
