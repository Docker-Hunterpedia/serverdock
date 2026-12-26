<script lang="ts">
	import StatusIcon from './StatusIcon.svelte';
	// The git source fields of a service (services.set_git_source): repository, branch, Dockerfile, context, how the
	// repository is reached (public, a stored token, or the GitHub App) and whether a push or webhook builds by itself.
	// The page decides what saving does; this form checks only what is plain to see, and the server checks the rest.
	import { tick, untrack } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Field from './Field.svelte';
	import type { GitSourceInput, GitToken, GithubStatus } from './builds';

	type Props = {
		/** The saved source, when editing. */
		initial?: { repo_url: string; branch: string; dockerfile?: string; method?: string; context_dir?: string; credential?: string; kind?: string; auto_deploy?: boolean; status_provider?: string; status_credential?: string };
		tokens: GitToken[] | undefined;
		github: GithubStatus | undefined;
		confirm: string;
		busy: boolean;
		/** Runs the save; an answer is the refusal to show (the form keeps what was typed). */
		onsave: (git: GitSourceInput) => Promise<string | undefined>;
		oncancel: () => void;
		/** Prefix of the field ids: a page may hold more than one form. */
		prefix?: string;
		/** What serverdock.toml says about the Dockerfile, when the live version's file names one. */
		dockerfileMark?: string;
		/** False for a static site that serves a folder of the repository: Railpack is not for it. */
		railpack?: boolean;
	};
	let { initial, tokens, github, confirm, busy, onsave, oncancel, prefix = 'gs', dockerfileMark = '', railpack = true }: Props = $props();
	const first = untrack(() => initial);

	let repo = $state(first?.repo_url ?? '');
	let branch = $state(first?.branch ?? 'main');
	let dockerfile = $state(first?.dockerfile && first.dockerfile !== 'Dockerfile' ? first.dockerfile : '');
	// Without the choice there is no Railpack (the server refuses that pair, so it should never be saved).
	let method: 'dockerfile' | 'railpack' = $state(untrack(() => railpack) && first?.method === 'railpack' ? 'railpack' : 'dockerfile');
	let context = $state(first?.context_dir ?? '');
	let access: 'public' | 'token' | 'github' = $state(first?.kind === 'github' ? 'github' : first?.credential ? 'token' : 'public');
	let credential = $state(first?.credential ?? '');
	let auto = $state(first?.auto_deploy ?? true);
	let statuses = $state(first?.status_provider ?? '');
	let statusCredential = $state(first?.status_credential ?? '');
	let errors: Record<string, string> = $state({});
	let summary: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();

	/** The token the build fetches with: its Dockerfile can read it, so it is never offered for statuses. */
	const fetching = $derived(access === 'token' ? credential : '');
	const id = (k: string) => `${prefix}-${k}`;
	const LABELS: Record<string, string> = { repo: 'Repository address', branch: 'Branch', credential: 'Git token', status: 'Status token' };

	async function fail(text: string, errs: Record<string, string>) {
		errors = errs;
		summary = text;
		links = Object.keys(errs).map((k) => ({ id: id(k), text: `${LABELS[k]}: ${errs[k]}` }));
		await tick();
		alerts?.focus();
	}
	function clear(e: Event) {
		const k = ((e.target as HTMLElement | null)?.id ?? '').replace(`${prefix}-`, '');
		if (k in errors) {
			const { [k]: _gone, ...rest } = errors;
			errors = rest;
		}
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const errs: Record<string, string> = {};
		const r = repo.trim();
		if (!/^https:\/\/[^\s/@]+\/\S+$/.test(r)) errs.repo = 'Enter the address as https://host/owner/repo, with no user name or token in it.';
		if (!branch.trim()) errs.branch = 'Enter the branch to build.';
		if (access === 'token' && !credential) errs.credential = tokens?.length ? 'Choose the stored token to use.' : 'No token is stored yet. Add one in Settings, Builds, or choose another way to reach the repository.';
		if (access !== 'github' && statuses && (!statusCredential || statusCredential === fetching)) errs.status = 'Choose the stored token that sends the statuses, or choose no statuses.';
		const n = Object.keys(errs).length;
		if (n) {
			await fail(`${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved.`, errs);
			return;
		}
		summary = null;
		links = [];
		const git: GitSourceInput = { repo_url: r, branch: branch.trim(), auto_deploy: auto, method };
		if (method === 'dockerfile' && dockerfile.trim()) git.dockerfile = dockerfile.trim();
		if (context.trim()) git.context_dir = context.trim();
		if (access === 'token') git.credential = credential;
		if (access === 'github') git.github = true;
		else {
			git.status_provider = statuses;
			if (statuses) git.status_credential = statusCredential;
		}
		const msg = await onsave(git);
		if (msg) await fail(msg, {});
	}
</script>

<p class="hint">Saving the source needs a fresh two-factor code. A new source reads <code>serverdock.toml</code> from the repository: whoever can push can then change the port, the command and more. You can switch that off under Settings.</p>
<form novalidate onsubmit={submit} oninput={clear} aria-busy={busy}>
	<Alerts error={summary} {links} bind:this={alerts} />
	<Field id={id('repo')} label="Repository address" bind:value={repo} autocomplete="off" inputmode="text" error={errors.repo} hint="For example https://github.com/owner/repo. Only https. Never put a token in the address." />
	<Field id={id('branch')} label="Branch" bind:value={branch} autocomplete="off" error={errors.branch} hint="The branch to build. A push to it builds when automatic builds are on." />
	{#if railpack}
		<fieldset>
			<legend>Build with</legend>
			<label class="chk"><input type="radio" name="{prefix}-method" value="dockerfile" bind:group={method} /> Dockerfile</label>
			<label class="chk"><input type="radio" name="{prefix}-method" value="railpack" bind:group={method} aria-describedby="{prefix}-rp-hint" /> Railpack (no Dockerfile needed)</label>
			<p id="{prefix}-rp-hint" class="hint">Railpack works out how to build the app and downloads what that needs. The app has to listen on the port in <code>PORT</code>, which is added to the variables.</p>
		</fieldset>
	{/if}
	{#if method === 'dockerfile'}
		<Field id={id('dockerfile')} label="Dockerfile (optional)" bind:value={dockerfile} autocomplete="off" hint={`Its path inside the context. Empty means Dockerfile.${dockerfileMark}`} />
	{/if}
	<Field id={id('context')} label="Context folder (optional)" bind:value={context} autocomplete="off" hint="A folder of the repository to build in. Empty means the root." />

	<fieldset>
		<legend>How ServerDock reaches the repository</legend>
		<label class="chk"><input type="radio" name="{prefix}-access" value="public" bind:group={access} /> Public repository, no sign-in</label>
		<label class="chk"><input type="radio" name="{prefix}-access" value="token" bind:group={access} /> A stored git token</label>
		<label class="chk"><input type="radio" name="{prefix}-access" value="github" bind:group={access} disabled={!github?.connected && first?.kind !== 'github'} aria-describedby="{prefix}-gh-hint" /> The GitHub App</label>
		<p id="{prefix}-gh-hint" class="hint">
			{#if github?.connected}
				The app must be installed on the repository, which must be on github.com. A push then builds and deploys by itself, and commit statuses are sent back.
			{:else if github}
				<span aria-hidden="true">○</span> The GitHub App is not connected. Connect it in <a href="/settings/builds">Settings, Builds</a>.
			{:else}
				<span aria-hidden="true">◌</span> Status unknown: the GitHub App could not be checked.
			{/if}
		</p>
	</fieldset>
	{#if access === 'token'}
		<p class="hint" data-testid="token-warning"><StatusIcon name="warn" /> The repository's Dockerfile can read this token: use a read-only token limited to the repositories you build.</p>
		<div class="field">
			<label for={id('credential')}>Git token</label>
			<p id="{id('credential')}-hint" class="hint">
				A token is sent only to its own host. {#if !tokens?.length}None is stored yet: add one in <a href="/settings/builds">Settings, Builds</a>.{/if}
			</p>
			<select id={id('credential')} bind:value={credential} aria-describedby="{id('credential')}-hint{errors.credential ? ` ${id('credential')}-error` : ''}" aria-invalid={errors.credential ? 'true' : undefined}>
				<option value="">Choose a token</option>
				{#each tokens ?? [] as t (t.name)}<option value={t.name}>{t.name} ({t.host})</option>{/each}
			</select>
			{#if errors.credential}<p id="{id('credential')}-error" class="error">{errors.credential}</p>{/if}
		</div>
	{/if}

	{#if access !== 'github'}
		<div class="field">
			<label for={id('statuses')}>Commit statuses</label>
			<select id={id('statuses')} bind:value={statuses} aria-describedby="{id('statuses')}-hint">
				<option value="">Send none</option>
				<option value="gitlab">GitLab</option>
				<option value="gitea">Gitea or Forgejo</option>
				<option value="bitbucket">Bitbucket Cloud</option>
			</select>
			<p id="{id('statuses')}-hint" class="hint">
				Shows each build and deploy on the commit.
				{#if statuses === 'bitbucket'}Bitbucket needs a link: statuses are sent only when the panel has its own domain.{/if}
			</p>
		</div>
		{#if statuses}
			<div class="field">
				<label for={id('status')}>Status token</label>
				<p id="{id('status')}-hint" class="hint">A stored token of the same host with write access to commit statuses. Use a different token from the one that fetches: the build never gets this one. {#if !(tokens ?? []).some((t) => t.name !== fetching)}None is stored yet: add one in <a href="/settings/builds">Settings, Builds</a>.{/if}</p>
				<select id={id('status')} bind:value={statusCredential} aria-describedby="{id('status')}-hint{errors.status ? ` ${id('status')}-error` : ''}" aria-invalid={errors.status ? 'true' : undefined}>
					<option value="">Choose a token</option>
					{#each (tokens ?? []).filter((t) => t.name !== fetching) as t (t.name)}<option value={t.name}>{t.name} ({t.host})</option>{/each}
				</select>
				{#if errors.status}<p id="{id('status')}-error" class="error">{errors.status}</p>{/if}
			</div>
		{/if}
	{/if}

	<label class="chk"><input type="checkbox" bind:checked={auto} aria-describedby="{prefix}-auto-hint" /> Build automatically</label>
	<p id="{prefix}-auto-hint" class="hint">On: a push to the branch (GitHub App) or a call to the webhook builds and deploys. Off: only Build now starts a build.</p>

	<div class="actions">
		<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : confirm}</button>
		<button type="button" onclick={oncancel}>Cancel</button>
	</div>
</form>

<style>
	form {
		max-width: 40rem;
	}
	fieldset {
		border: 0;
		margin: 0 0 0.75rem;
		padding: 0;
		min-width: 0;
	}
	legend {
		font-weight: 600;
		padding: 0;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
		overflow-wrap: anywhere; /* one long word beside the box, with large text */
	}
	.chk input {
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	select {
		min-height: var(--target);
		max-width: 100%;
	}
</style>
