<script lang="ts">
	import Line from '../../../../../../../lib/Line.svelte';
	import { LOCKED_REFUSAL } from '../../../../../../../lib/lock';
	import StatusIcon from '../../../../../../../lib/StatusIcon.svelte';
	// Service > Builds (plan 0007): the git source, the builds with a live log, and the webhook.
	// Loaded on opening and by Refresh; nothing polls except the log of a running build (BuildLog).
	import { onDestroy, onMount, tick } from 'svelte';
	import type { ImageHook } from '../../../../../../../lib/ci';
	import { ApiError, runAction } from '../../../../../../../lib/api';
	import {
		BUILDS_DOCS_URL,
		buildState,
		buildUnfinished,
		commitURL,
		getBuild,
		getGithubStatus,
		listBuilds,
		listGitTokens,
		shortCommit,
		stageWord,
		triggerWord,
		type BuildGet,
		type BuildItem,
		type GitSourceInput,
		type GitToken,
		type GithubStatus,
		type StartedBuild
	} from '../../../../../../../lib/builds';
	import BuildLog from '../../../../../../../lib/BuildLog.svelte';
	import Badge from '../../../../../../../lib/Badge.svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import { getConfigFile, mark, overriddenNotice, type ConfigFile } from '../../../../../../../lib/configfile';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import FormDialog from '../../../../../../../lib/FormDialog.svelte';
	import GuideLink from '../../../../../../../lib/GuideLink.svelte';
	import WhyCard from '../../../../../../../lib/WhyCard.svelte';
	import { deployLines } from '../../../../../../../lib/pushcheck';
	import { takeBuildQueued } from '../../../../../../../lib/flow.svelte';
	import { closed } from '../../../../../../../lib/me.svelte';
	import { docUrl } from '../../../../../../../lib/site';
	import { whyBuildFailed } from '../../../../../../../lib/whyfailed';
	import GitSourceForm from '../../../../../../../lib/GitSourceForm.svelte';
	import ResponsiveTable from '../../../../../../../lib/ResponsiveTable.svelte';
	import WebhookCard from '../../../../../../../lib/WebhookCard.svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { FOLDER_REASON, can, isAdmin, usesServerFolder } from '../../../../../../../lib/me.svelte';
	import { deployPath, loadErrorMessage, mutationMessage, notDone } from '../../../../../../../lib/services';
	import { builtHere } from '../../../../../../../lib/versions';
	import { absolute } from '../../../../../../../lib/time';

	const ctx = useService();
	const svc = $derived(ctx.service!);
	const git = $derived(svc.git ?? undefined);
	const folder = $derived(!isAdmin() && usesServerFolder(svc));

	let builds: BuildItem[] | undefined = $state();
	// No git source, and the code comes from a folder sent with `serverdock up`.
	const uploaded = $derived(!git && (builtHere(svc.image_ref) || !!builds?.some((b) => b.source === 'upload')));
	let buildsError: string | null = $state(null);
	let selected: number | undefined = $state();
	let detail: BuildGet | undefined = $state();
	let tokens: GitToken[] | undefined = $state();
	let github: GithubStatus | undefined = $state();
	let editing = $state(false);
	let saving = $state(false);
	let confirmDialog: ConfirmDialog | undefined = $state();
	let formDialog: FormDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	const columns = [
		{ key: 'number', label: 'Build' },
		{ key: 'state', label: 'State', phone: 'state' },
		{ key: 'commit', label: 'Commit', phone: 'detail' },
		{ key: 'trigger', label: 'Started by', phone: 'row' },
		{ key: 'when', label: 'When', phone: 'row' },
		{ key: 'deploy', label: 'Deploy', phone: 'row' }
	];

	// Build in GitHub Actions (plan 0045 F). The steps are loaded when they are opened, or when the app has a deploy hook.
	let ci = $state(false);
	let ciAsked = $state(false);
	let hook: ImageHook | undefined = $state();
	let ciSteps: { load: () => Promise<void> } | undefined = $state();
	// A database has its own image, and a static site is built here.
	const ciOffered = $derived(isAdmin() && !svc.database && !svc.static);

	// The builders chosen for the whole panel; which one applies depends on the app's server's processor.
	let builders: { server_amd64: string; server_arm64: string } | null | undefined = $state();
	const runsOn = $derived.by(() => {
		if (builders === undefined) return 'Reading…';
		if (builders === null) return 'Status unknown';
		const chosen = (['amd64', 'arm64'] as const).filter((a) => builders![`server_${a}`]).map((a) => `${builders![`server_${a}`]} for ${a}`);
		return chosen.length ? `${chosen.join(', ')}; otherwise this server` : 'This server';
	});

	async function loadHook() {
		if (!ciOffered || !can('image_hooks.get')) return;
		const ref = ctx.ref;
		try {
			const out = await runAction<ImageHook>('image_hooks.get', { service: ref });
			if (ctx.ref !== ref) return;
			hook = out;
			if (out.exists) ci = true;
		} catch {
			/* the button still opens the steps, which say when the hook cannot be read */
		}
	}

	async function closeSteps(build: boolean) {
		ci = ciAsked = false;
		if (build && !git) editing = true;
		await tick();
		document.getElementById(build && !git ? 'c-source-title' : 'open-ci')?.focus();
	}

	/** The form takes the place of the button, and Cancel gives it back: focus goes with each. */
	async function showSource(open: boolean) {
		editing = open;
		await tick();
		document.getElementById(open ? 'gs-repo' : 'edit-git')?.focus();
	}

	async function loadBuilds() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const ref = ctx.ref;
		try {
			const out = await listBuilds(ref, c.signal);
			if (c !== ctrl || ctx.ref !== ref) return;
			builds = out;
			buildsError = null;
			if (selected !== undefined && !out.some((b) => b.number === selected)) {
				selected = undefined;
				detail = undefined;
			}
			if (selected !== undefined) await loadDetail(selected);
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) buildsError = msg;
		}
	}
	async function loadDetail(n: number) {
		const ref = ctx.ref;
		try {
			const out = await getBuild(ref, n);
			if (ctx.ref === ref && selected === n) detail = out;
		} catch (e) {
			const msg = await loadErrorMessage(e);
			if (msg !== undefined && ctx.ref === ref) buildsError = msg;
		}
	}
	async function loadBuilders() {
		try {
			builders = await runAction<{ server_amd64: string; server_arm64: string }>('builds.settings_get');
		} catch {
			builders = null; // said as unknown
		}
	}
	async function loadChoices() {
		// What the form offers: a convenience. Without them the form still opens and the server checks.
		if (!can('services.set_git_source')) return;
		const [t, g] = await Promise.allSettled([listGitTokens(), getGithubStatus()]);
		if (t.status === 'fulfilled') tokens = t.value;
		if (g.status === 'fulfilled') github = g.value;
	}
	// serverdock.toml: the Dockerfile it names wins over the one saved here. Only an administrator may read it.
	let config: ConfigFile | undefined = $state();
	onMount(() => {
		if (isAdmin())
			void getConfigFile(ctx.ref).then(
				(c) => (config = c),
				() => undefined
			);
		ctx.extraRefresh = () => {
			void loadBuilds();
			void ciSteps?.load();
			if (isAdmin()) void loadBuilders();
		};
		void loadHook();
		const queued = takeBuildQueued(ctx.ref);
		void loadBuilds().then(async () => {
			if (queued === undefined) return;
			await select(queued);
			ctx.say(`Build #${queued} is queued; it deploys when it succeeds.`);
		});
		void loadChoices();
		if (isAdmin()) void loadBuilders();
		return () => {
			ctx.extraRefresh = undefined;
		};
	});
	onDestroy(() => ctrl?.abort());

	async function select(n: number) {
		selected = n;
		detail = undefined;
		await loadDetail(n);
		await tick();
		document.getElementById('build-h')?.focus();
	}

	/** The log says the build ended: reload the list, the build and the service, and say the result once. */
	async function finished() {
		const n = selected;
		await loadBuilds();
		await ctx.load(false);
		if (n !== undefined && detail && detail.build.number === n) {
			const s = buildState(detail.build.status);
			ctx.say(`Build #${n} ${s.word.toLowerCase()}.${detail.build.reason ? ` ${detail.build.reason}` : ''}`);
		}
	}

	async function saveGit(input: GitSourceInput): Promise<string | undefined> {
		const ref = ctx.ref;
		const end = ctx.begin('Saving the git source…');
		if (!end) return 'Another action on this service is still running. Wait for it to finish, then try again.';
		saving = true;
		try {
			const was = !!git;
			const out = await runAction<{ notice?: string }>('services.set_git_source', { service: ref, git: input });
			if (ctx.ref !== ref) return undefined;
			editing = false;
			await ctx.load(false);
			ctx.say(overriddenNotice(out.notice) || (was ? 'Git source saved. It applies to the next build.' : 'Git source saved. This service now builds from git: use Build now to start the first build.'));
			await tick();
			document.getElementById('edit-git')?.focus();
			return undefined;
		} catch (e) {
			ctx.status = '';
			if (!(e instanceof ApiError) || e.status === 401) {
				if (ctx.ref === ref) await ctx.fail(e);
				return undefined;
			}
			return notDone('Not saved: ', e);
		} finally {
			saving = false;
			end();
		}
	}

	async function startBuild() {
		if (!git || !ctx.idle()) return;
		if (svc.lock) return ctx.alert(LOCKED_REFUSAL);
		const ref = ctx.ref;
		const check = svc.push_check;
		if (check?.warning) {
			const ok = await confirmDialog?.ask({ title: `Build and deploy ${ref}?`, lines: deployLines(check), confirm: 'Build and deploy' });
			if (!ok || ctx.ref !== ref) return;
		}
		const end = ctx.begin('Build request sent, waiting for the answer…');
		if (!end) return;
		try {
			const out = await runAction<StartedBuild>('builds.start', { service: ref });
			if (ctx.ref !== ref) return;
			await loadBuilds();
			ctx.say(out.status === 'duplicate' ? `That commit was already built or queued: build #${out.build}.` : `Build #${out.build} queued. It runs in the background: its log is below.`);
			await select(out.build);
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			end();
		}
	}

	async function cancel() {
		if (!detail || !ctx.idle()) return;
		const ref = ctx.ref;
		const n = detail.build.number;
		const ok = await confirmDialog?.ask({
			title: `Cancel build #${n}?`,
			lines: ['The build stops and nothing is deployed from it. The version that is live keeps running.'],
			confirm: 'Cancel build',
			danger: true
		});
		if (!ok) {
			ctx.say(`Build #${n} was not cancelled.`);
			return;
		}
		const end = ctx.begin('Cancelling the build…');
		if (!end) return;
		try {
			const out = await runAction<{ status: string }>('builds.cancel', { service: ref, number: n });
			if (ctx.ref !== ref) return;
			await loadBuilds();
			ctx.say(out.status === 'cancelling' ? `Build #${n} is stopping.` : `Build #${n} cancelled.`);
		} catch (e) {
			if (ctx.ref === ref) await ctx.fail(e);
		} finally {
			end();
		}
	}

	async function toImage() {
		if (!git || !ctx.idle()) return;
		const ref = ctx.ref;
		let closed = false;
		const asked = formDialog?.ask(
			{
				title: `Switch ${ref} to an image`,
				lines: ['The service stops building from git and deploys an image instead, with the next deploy. The version that is live keeps running. Builds already made stay in the history.'],
				label: 'Image',
				hint: 'For example nginx:1.27 or ghcr.io/owner/app@sha256:…',
				value: '',
				confirm: 'Switch to this image',
				invalid: 'Enter the image to deploy, with a tag or a digest.',
				working: 'Switching the source'
			},
			async (image) => {
				try {
					await runAction('services.set_source', { service: ref, image_ref: image });
					if (ctx.ref === ref) {
						await ctx.load(false);
						ctx.say(`${ref} now deploys ${image}. Use Deploy to run it.`);
					}
					return undefined;
				} catch (e) {
					if (!(e instanceof ApiError) || e.status === 401) {
						if (ctx.ref === ref) await ctx.fail(e);
						return undefined;
					}
					const msg = mutationMessage(e);
					if (closed && ctx.ref === ref) await ctx.alert(notDone('Not switched: ', e));
					return msg;
				}
			}
		);
		void asked?.then(() => (closed = true));
	}

	const tone = (s: string) => (s === 'failed' ? 'strong' : s === 'unknown' ? 'dashed' : 'normal');
</script>

<ConfirmDialog bind:this={confirmDialog} />
<FormDialog bind:this={formDialog} />

<div class="stack"><Card landmark={false} id="c-source" title="Source" subpage testid="card-source">
	{#snippet actions()}<GuideLink href={docUrl('guides/missed-pushes/')} about="pushes missed while ServerDock was down" />{/snippet}
	{#if editing}
		<GitSourceForm initial={git} {tokens} {github} busy={saving} confirm={git ? 'Save source' : 'Save and build from git'} onsave={saveGit} oncancel={() => showSource(false)} dockerfileMark={mark(config, 'build.dockerfile')} railpack={!svc.static || svc.static.dir.startsWith('/')} />
	{:else if git}
		<dl class="kv wide">
			<dt>Repository</dt>
			<dd><code data-testid="git-repo">{git.repo_url}</code></dd>
			<dt>Branch</dt>
			<dd><code>{git.branch}</code></dd>
			{#if git.method === 'railpack'}
				<dt>Build with</dt>
				<dd data-testid="git-method">Railpack (no Dockerfile needed)</dd>
			{:else}
				<dt>Dockerfile</dt>
				<dd><code>{git.dockerfile}</code>{#if mark(config, 'build.dockerfile')}<br />{mark(config, 'build.dockerfile')}{/if}</dd>
			{/if}
			<!-- A member may not read the setting. -->
			{#if isAdmin()}
				<dt>Builds run on</dt>
				<dd data-testid="builds-run-on">{runsOn} (<a href="/settings/builds">Settings, Builds</a>)</dd>
			{/if}
			<dt>Context</dt>
			<dd>{git.context_dir ? git.context_dir : 'The repository root'}</dd>
			<dt>Access</dt>
			<dd>{git.kind === 'github' ? `The GitHub App${git.github_repo ? ` (${git.github_repo})` : ''}` : git.credential ? `Git token ${git.credential}` : 'Public repository, no sign-in'}</dd>
			{#if git.status_provider}
				<dt>Commit statuses</dt>
				<dd data-testid="git-statuses">{git.status_provider === 'gitlab' ? 'GitLab' : git.status_provider === 'gitea' ? 'Gitea or Forgejo' : 'Bitbucket Cloud'}, with token {git.status_credential}</dd>
			{/if}
			<dt>Automatic builds</dt>
			<dd data-testid="git-auto"><span aria-hidden="true">{git.auto_deploy ? '●' : '○'}</span> {git.auto_deploy ? 'On' : 'Off'}</dd>
		</dl>
		{#if git.token_lost}
			<p class="warn" data-testid="token-lost"><StatusIcon name="error" /> The stored token was lost with the master key, so builds fail. {#if isAdmin()}Save the token again in <a href="/settings/builds">Settings, Builds</a>.{:else}An administrator has to save the token again.{/if}</p>
		{/if}
		{#if git.status_token_lost}
			<p class="warn"><StatusIcon name="error" /> The status token was lost with the master key, so no commit status is sent. {#if isAdmin()}Save the token again in <a href="/settings/builds">Settings, Builds</a>.{:else}An administrator has to save the token again.{/if}</p>
		{/if}
		{#if isAdmin()}
			<div class="actions">
				<button type="button" id="edit-git" onclick={() => showSource(true)}>Edit source</button>
				<button type="button" onclick={toImage}>Switch to an image</button>
				{#if ciOffered && !ci}<button type="button" id="open-ci" onclick={() => (ci = ciAsked = true)}>Build in GitHub Actions</button>{/if}
			</div>
			<p class="hint">Switching to an image stops building from git; the next deploy pulls the image you name.</p>
		{:else}
			<p class="hint">Changing the source and its webhook needs an administrator.</p>
		{/if}
	{:else}
		<div data-testid="source-empty">
			{#if uploaded}
				<p>This app is built here from a folder sent with <code>serverdock up</code>. To deploy new code, run <code>serverdock up</code> again in that folder.</p>
			{:else}
				<p>This service deploys the image <code>{svc.image_ref}</code>.</p>
				{#if hook?.exists}<p data-testid="source-ci">A deploy hook for GitHub Actions is set up: see below.</p>{/if}
			{/if}
			{#if isAdmin()}
				<p class="hint">To build from a Dockerfile in a git repository instead, add a git source. A push or a webhook call can then build and deploy it.</p>
				<div class="actions">
					<button type="button" id="edit-git" class="primary" onclick={() => showSource(true)}>Build from a git repository</button>
					{#if ciOffered && !ci}<button type="button" id="open-ci" onclick={() => (ci = ciAsked = true)}>Build in GitHub Actions</button>{/if}
				</div>
			{:else}
				<p class="hint">Building from a git repository instead needs an administrator to add the source.</p>
			{/if}
			<p><a href={BUILDS_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about git builds (opens GitHub)</a></p>
		</div>
	{/if}
</Card></div>

{#if ci}
	<div class="stack">
		{#await import('../../../../../../../lib/CiDeploy.svelte')}
			<p class="note">Loading the steps…</p>
		{:then { default: CiDeploy }}
			{#key ctx.ref}
				<CiDeploy bind:this={ciSteps} {ctx} focus={ciAsked} initial={hook} onhook={(exists) => (hook = hook && { ...hook, exists })} onclose={(build) => void closeSteps(build)} />
			{/key}
		{:catch}
			<p class="note" role="alert">The steps could not be loaded. Reload the page.</p>
		{/await}
	</div>
{/if}

{#if git || uploaded}
	<div class="stack"><Card landmark={false} id="c-builds" title="Builds" testid="card-builds">
		{#snippet actions()}
			{#if git && !folder && !ctx.noStart}<button type="button" class="primary" onclick={startBuild} aria-disabled={ctx.busy || ctx.service?.lock ? 'true' : undefined} aria-describedby={ctx.service?.lock ? 'lock-text' : undefined}>Build now</button>{/if}
		{/snippet}
		{#if folder}<p class="hint">{FOLDER_REASON}</p>{/if}
		{#if ctx.changeRefusal}<p class="hint" data-testid="moved-reason">{ctx.changeRefusal}</p>{/if}
		{#if buildsError}
			<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not read the builds. {buildsError}</p>
			<p><button type="button" onclick={() => void loadBuilds()}>Try again</button></p>
		{:else if !builds}
			<p class="note">Loading the builds…</p>
		{:else if builds.length === 0}
			<div data-testid="builds-empty">
				<p>No build has run yet.</p>
				{#if !git}<p class="hint">Run <code>serverdock up</code> in the app's folder to build and deploy it.</p>{:else if !folder}<p class="hint">Build now builds the newest commit of <code>{git.branch}</code> and deploys it when it succeeds.</p>{/if}
				<p><a href={BUILDS_DOCS_URL} target="_blank" rel="noopener noreferrer">Read about git builds (opens GitHub)</a></p>
			</div>
		{:else}
			<ResponsiveTable caption="Builds of this service, newest first" hideCaption {columns} rows={builds} rowKey={(b: BuildItem) => b.number} rowLabel={(b: BuildItem) => `Build #${b.number}`} empty="No build has run yet.">
				{#snippet phone(b: BuildItem)}
					{const s = $derived(buildState(b.status))}
					{const href = $derived(commitURL(git?.repo_url, b.commit))}
					<Line facts={[b.caught_up ? 'caught up after a restart: no delivery was received' : triggerWord(b.trigger), absolute(b.created_at)]}>
						{#snippet name()}<button type="button" aria-pressed={selected === b.number} onclick={() => void select(b.number)}>Build #{b.number}<span class="sr"> (show its log)</span>{#if selected === b.number}<span aria-hidden="true">{' '}(open)</span>{/if}</button>{/snippet}
						{#snippet badge()}<Badge symbol={s.symbol} icon={s.icon} word={s.word} tone={tone(b.status)} class="build-state" />{/snippet}
						{#snippet more()}
							{#if b.source === 'upload'}uploaded folder
							{:else if href}<a {href} target="_blank" rel="noopener noreferrer"><code>{shortCommit(b.commit)}</code><span class="sr"> (opens GitHub)</span></a>
							{:else if shortCommit(b.commit)}<code>{shortCommit(b.commit)}</code>
							{:else}commit not fetched{/if}
							{#if b.deploy}{' '}· <a href={deployPath(ctx.project, ctx.name, b.deploy)}>Deploy #{b.deploy}</a>{/if}
						{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(b: BuildItem, key: string)}
					{#if key === 'number'}
						<button type="button" class="linklike" aria-pressed={selected === b.number} onclick={() => void select(b.number)}>{#if selected === b.number}<span class="mark" aria-hidden="true">▸</span>{/if}Build #{b.number}<span class="sr"> (show its log)</span>{#if selected === b.number}<!-- the pressed state already says it to a screen reader; the word says it to the eye, also in forced colours --><span aria-hidden="true" class="open">(open)</span>{/if}</button>
					{:else if key === 'state'}
						{const s = $derived(buildState(b.status))}
						<Badge symbol={s.symbol} icon={s.icon} word={s.word} tone={tone(b.status)} class="build-state" />
					{:else if key === 'commit' && b.source === 'upload'}
						Uploaded folder
					{:else if key === 'commit'}
						{const href = $derived(commitURL(git?.repo_url, b.commit))}
						{#if href}<a {href} target="_blank" rel="noopener noreferrer"><code>{shortCommit(b.commit)}</code><span class="sr"> (opens GitHub)</span></a>{:else if shortCommit(b.commit)}<code>{shortCommit(b.commit)}</code>{:else}<span class="muted"><span aria-hidden="true">◌</span> Not fetched</span>{/if}
					{:else if key === 'trigger'}
						{b.caught_up ? 'Caught up after a restart: no delivery was received' : triggerWord(b.trigger)}
					{:else if key === 'when'}
						{absolute(b.created_at)}
					{:else if key === 'deploy'}
						{#if b.deploy}<a href={deployPath(ctx.project, ctx.name, b.deploy)}>Deploy #{b.deploy}</a>{:else}None{/if}
					{/if}
				{/snippet}
			</ResponsiveTable>
		{/if}

		{#if selected !== undefined}
			<section class="detail" aria-labelledby="build-h" data-testid="build-detail">
				<!-- svelte-ignore a11y_no_noninteractive_tabindex (tabindex -1: focus lands here when a build is picked; never a tab stop) -->
				<h3 id="build-h" tabindex="-1">Build #{selected}</h3>
				{#if !detail}
					<p class="note">Loading the build…</p>
				{:else}
					{const b = $derived(detail.build)}
					{const s = $derived(buildState(b.status))}
					<dl class="kv wide">
						<dt>State</dt>
						<dd><Badge symbol={s.symbol} icon={s.icon} word={s.word} tone={tone(b.status)} class="build-state" />{#if buildUnfinished(b.status) && stageWord(b.stage)}{' '}<span class="muted">· {stageWord(b.stage)}</span>{/if}</dd>
						{#if b.source === 'upload'}
							<dt>Source</dt>
							<dd>Uploaded folder</dd>
						{:else}
							<dt>Branch</dt>
							<dd><code>{b.ref}</code></dd>
							<dt>Commit</dt>
							<dd>{#if b.commit}<code>{b.commit}</code>{:else}<span aria-hidden="true">◌</span> Not fetched{/if}</dd>
						{/if}
						{#if b.method}
							<dt>Built with</dt>
							<dd data-testid="built-with">{b.method === 'railpack' ? 'Railpack' : 'Dockerfile'}</dd>
						{/if}
						{#if b.builder}
							<dt>{b.status === 'succeeded' ? 'Built on' : 'Sent to'}</dt>
							<dd>{b.builder} (builder server)</dd>
						{/if}
						<dt>Started</dt>
						<dd>{b.started_at ? absolute(b.started_at) : 'Not started'}</dd>
						<dt>Finished</dt>
						<dd>{b.finished_at ? absolute(b.finished_at) : buildUnfinished(b.status) ? 'Not finished' : 'Unknown'}</dd>
					</dl>
					{#if b.status === 'queued' && detail.waits_for_build}
						{const ahead = $derived(detail.waits_for_build)}
						<p data-testid="waits-for-build">Waits for <a href="/services/{ahead.service.split('/').map(encodeURIComponent).join('/')}/builds">build #{ahead.build} of {ahead.service}</a>, which can be cancelled there.</p>
					{/if}
					{#if b.status === 'failed' || b.status === 'cancelled' || b.status === 'superseded'}
						{#if b.status === 'failed'}
							{const why = $derived(whyBuildFailed({ project: ctx.project, name: ctx.name, build: b, server: svc.server, admin: isAdmin(), open: (href) => !closed(href) }))}
							<div class="why" data-testid="why-failed">
								<div class="why-head">
									<h4>Why it failed</h4>
									<GuideLink href={docUrl('guides/why-a-deploy-failed/')} about="why a build failed" />
								</div>
								{#key b.number}<WhyCard {why} reason={b.reason || 'The build failed. The log below may say why.'} reasonTestid="build-reason" />{/key}
							</div>
						{:else}
							<p class="warn" data-testid="build-reason"><StatusIcon name="error" /> {b.reason || `The build was ${s.word.toLowerCase()}.`}</p>
						{/if}
						{#if b.source === 'upload'}<p>The uploaded files are not kept. Run <code>serverdock up</code> again to try once more.</p>{/if}
					{/if}
					{#if b.deploy}<p>It queued <a href={deployPath(ctx.project, ctx.name, b.deploy)}>deploy #{b.deploy}</a>.</p>{/if}
					{#if detail.cancellable}
						<p><button type="button" onclick={cancel} aria-disabled={ctx.busy ? 'true' : undefined}>Cancel build #{b.number}</button></p>
					{/if}
					<BuildLog service={ctx.ref} number={b.number} headingId="build-h" onfinished={finished} />
				{/if}
			</section>
		{/if}
	</Card></div>

	{#if git && isAdmin()}<div class="stack"><WebhookCard {ctx} /></div>{/if}
{/if}

<style>
	/* A build's reason may name a long key of serverdock.toml. */
	[data-testid='build-reason'] {
		overflow-wrap: anywhere;
		min-width: 0;
	}
	/* On a phone, label over value: twice the text otherwise leaves the value a few characters wide. */
	@media (max-width: 25rem) {
		.kv.wide {
			grid-template-columns: minmax(0, 1fr);
			gap: 0.25rem;
		}
	}
	.detail {
		margin-top: 1.25rem;
		padding-top: 0.5rem;
		border-top: 1px solid var(--line-2);
	}
	.detail h3 {
		margin: 0.5rem 0;
		font-size: 1rem;
	}
	.detail h3:focus {
		outline: none;
	}
	.muted {
		color: var(--muted);
	}
	.why {
		margin: 0.75rem 0;
		padding: 0.75rem 1rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		min-width: 0;
	}
	.why-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		margin-bottom: 0.5rem;
	}
	.why-head h4 {
		margin: 0;
		font-size: 0.9375rem;
	}
	.warn {
		font-weight: 600;
	}
	button.linklike {
		min-height: var(--target);
		font-weight: 600;
	}
	/* Svelte trims a space at the edge of an {#if}: margins keep the mark and the word apart. */
	.mark {
		margin-inline-end: 0.3em;
	}
	.open {
		margin-inline-start: 0.3em;
	}
	button.linklike[aria-pressed='true'] {
		border-width: 2px;
	}
</style>
