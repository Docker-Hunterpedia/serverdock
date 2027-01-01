<script lang="ts">
	// The settings of a project's previews (plan 0045 F2; previews.settings_set replaces them all). No stored value is
	// ever returned: a stored variable or password is kept unless a new one is typed. The webhook's secret is
	// answered once and is held here only until it is marked as saved.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import { ApiError, runAction } from './api';
	import { webhookUrl, listGitTokens, type GitToken } from './builds';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Field from './Field.svelte';
	import { holdWhile } from './leave';
	import OnceSecret from './OnceSecret.svelte';
	import type { HookReset, PreviewSettings, PreviewSettingsInput, PreviewSettingsSaved, PreviewVariable } from './previews';
	import { listServers } from './servers';
	import { getService } from './services';
	import StatusIcon from './StatusIcon.svelte';
	import { absolute } from './time';

	type Props = {
		settings: PreviewSettings;
		say: (message: string) => void;
		failure: (e: unknown, nothing?: string, field?: { id: string; label: string; message: string }) => Promise<void>;
		saved: () => Promise<void>;
	};
	let { settings, say, failure, saved }: Props = $props();

	type Row = { service: string; name: string; value: string; secret: boolean; build: boolean; stored: boolean; storedSecret: boolean; lost: boolean; drop: boolean };

	const MB = 1024 * 1024;
	const size = (mb: number) => (mb >= 1024 ? `${+(mb / 1024).toFixed(1)} GB` : `${mb} MB`);

	/** The names the project uses today, with what is stored for previews. */
	function rows(s: PreviewSettings): Row[] {
		const stored = new Map((s.variables ?? []).map((v) => [`${v.service}\n${v.name}`, v]));
		const out: Row[] = [];
		const add = (service: string, name: string) => {
			const v = stored.get(`${service}\n${name}`);
			stored.delete(`${service}\n${name}`);
			out.push({ service, name, value: '', secret: v ? v.secret : true, build: !!v?.build, stored: !!v && !v.lost, storedSecret: !!v?.secret, lost: !!v?.lost, drop: false });
		};
		for (const svc of s.services ?? []) for (const name of svc.variables ?? []) add(svc.name, name);
		for (const v of [...stored.values()]) add(v.service, v.name);
		return out;
	}

	// The form starts from what is stored and is not reset by a reload while it is being filled.
	const initial = untrack(() => settings);
	let enabled = $state(initial.configured ? initial.enabled : true);
	let provider = $state(initial.provider ?? 'github');
	let repository = $state(initial.repository ?? '');
	let credential = $state(initial.credential ?? '');
	let statusCredential = $state(initial.status_credential ?? '');
	let composePath = $state(initial.compose_path ?? '');
	let server = $state(initial.server ?? '');
	let baseDomain = $state(initial.base_domain ?? '');
	let useWildcard = $state(initial.use_wildcard);
	let sharedSiteOK = $state(initial.shared_site_ok);
	let forks = $state(initial.forks);
	let maxOpen = $state(String(initial.max_open));
	let maxAge = $state(String(initial.max_age_days));
	let memory = $state(String(initial.memory_mb));
	let cpus = $state(String(initial.cpus_milli));
	let variables = $state(rows(initial));
	let seed: string[] = $state([...(initial.seed ?? [])]);
	let loginUser = $state(initial.login_user ?? '');
	let loginPassword = $state('');
	let added = $state({ service: initial.services?.[0]?.name ?? '', name: '' });

	let tokens: GitToken[] = $state([]);
	let servers: string[] = $state([]);
	let busy = $state(false);
	/** A request whose answer may carry the webhook's secret is on its way. */
	let making = false;
	holdWhile(
		() => making,
		() => say('Wait for the answer: a secret in it is shown once.')
	);
	let secret: string | null = $state(null);
	/** What the form refuses before it sends, by field. */
	let errors: Record<string, string | undefined> = $state({});
	let confirmDialog: ConfirmDialog | undefined = $state();

	onMount(() => {
		// Choices for the form: without them it still opens, and the server checks what is saved.
		void listGitTokens().then((t) => (tokens = t), () => {});
		void listServers().then((o) => (servers = o.servers.map((s) => s.name)), () => {});
		if (initial.configured) return;
		// A first setup starts from the project's git service (only services.get says where it builds from).
		void startFromGit().catch(() => {});
	});
	async function startFromGit() {
		for (const svc of initial.services ?? []) {
			const git = (await getService(`${initial.project}/${svc.name}`)).git;
			if (repository) return; // typed meanwhile
			if (!git) continue;
			repository = git.repo_url;
			if (git.repo_url.startsWith('https://github.com/')) return;
			const host = git.repo_url.replace(/^https:\/\//, '').split('/')[0];
			provider = git.status_provider === 'gitlab' || git.status_provider === 'gitea' ? git.status_provider : host.startsWith('gitlab') ? 'gitlab' : '';
			return;
		}
	}
	/** The page shows another project, or is gone: a late answer says and moves nothing. */
	let gone = false;
	onDestroy(() => {
		gone = true;
		secret = null;
	});

	const services = $derived(settings.services ?? []);
	const databases = $derived(services.filter((s) => s.database));
	const files = $derived(services.flatMap((s) => (s.files ?? []).map((f) => `${s.name}: ${f}`)));
	const need = $derived((Number(maxOpen) || 0) * services.length * (Number(memory) || 0));
	const have = $derived(settings.server_memory_bytes && (settings.server ?? '') === server ? Math.round(settings.server_memory_bytes / MB) : 0);
	const unprotected = $derived(!loginUser && services.some((s) => s.has_address && !s.has_login));

	async function focus(id: string) {
		await tick();
		document.getElementById(id)?.focus();
	}
	async function show(s: string) {
		secret = s;
		await focus('pv-secret-h');
	}

	const LIMITS = [
		['pv-max', 'maxOpen', 1, 20],
		['pv-age', 'maxAge', 1, 90],
		['pv-memory', 'memory', 64, 65536],
		['pv-cpus', 'cpus', 50, 64000]
	] as const;

	/** Says at each wrong field what is wrong with it; false sends nothing. */
	async function check(): Promise<boolean> {
		const values = { maxOpen, maxAge, memory, cpus };
		const found: [string, string][] = [];
		if (!provider) found.push(['pv-provider', 'Choose the git host.']);
		if (enabled && !repository.trim()) found.push(['pv-repository', 'Enter the repository.']);
		if (enabled && !baseDomain.trim()) found.push(['pv-domain', 'Enter the domain for previews.']);
		for (const [id, key, min, max] of LIMITS) {
			const v = values[key].trim();
			// A deploy takes a processor limit only in steps of 50.
			const step = key === 'cpus' ? 50 : 1;
			if (!/^[0-9]+$/.test(v) || Number(v) < min || Number(v) > max || Number(v) % step) found.push([id, `Enter a whole number from ${min} to ${max}${step > 1 ? `, in steps of ${step}` : ''}.`]);
		}
		if (loginUser.trim() && !loginPassword && loginUser.trim() !== (settings.login_user ?? '')) found.push(['pv-password', 'Enter a password for this login.']);
		errors = Object.fromEntries(found);
		if (!found.length) return true;
		say('The settings were not saved. Check the marked fields.');
		await focus(found[0][0]);
		return false;
	}

	/** The server names the field a save was refused for ("base_domain: …", "variable NAME of service: …"). */
	const FIELDS: Record<string, [string, string]> = {
		repository: ['pv-repository', 'Repository'],
		base_domain: ['pv-domain', 'Domain for previews'],
		compose_path: ['pv-compose', 'Compose file (optional)'],
		server: ['pv-server', 'Server'],
		credential: ['pv-credential', 'Token that fetches'],
		status_credential: ['pv-status', 'Token that sends commit statuses'],
		max_open: ['pv-max', 'Previews open at once'],
		max_age_days: ['pv-age', 'Days after the last push before removal'],
		memory_mb: ['pv-memory', 'Memory per container'],
		cpus_milli: ['pv-cpus', 'Processor per container'],
		login_user: ['pv-user', 'User name'],
		login_password: ['pv-password', 'Password']
	};
	function refusedField(text: string): { id: string; label: string; message: string } | undefined {
		const v = /^variable ([A-Za-z_][A-Za-z0-9_]*) of ([a-z0-9-]+): (.*)$/.exec(text);
		if (v && variables.some((x) => x.name === v[1] && x.service === v[2])) return { id: `pv-v-${v[2]}-${v[1]}`, label: `${v[1]} of ${v[2]}`, message: v[3] };
		const m = /^([a-z_]+): (.*)$/.exec(text);
		const f = m && FIELDS[m[1]];
		// The token fields are on the page only for a host other than GitHub.
		return f && !(provider === 'github' && f[0].endsWith('credential')) && !(provider === 'github' && f[0] === 'pv-status') ? { id: f[0], label: f[1], message: m![2] } : undefined;
	}

	/** One save at a time. */
	async function run(saying: string, fn: () => Promise<void>) {
		if (busy) return;
		busy = true;
		say(saying);
		const from = document.activeElement as HTMLElement | null;
		try {
			await fn();
		} catch (e) {
			if (gone) return;
			const at = e instanceof ApiError ? refusedField(e.message) : undefined;
			if (at) errors = { [at.id]: at.message };
			await failure(e, 'Nothing was saved.', at);
		} finally {
			busy = false;
			// Enter in a field: the field was inert while busy and lost the focus.
			await tick();
			if (!gone && (!document.activeElement || document.activeElement === document.body)) from?.focus();
		}
	}

	function input(): PreviewSettingsInput {
		const list: PreviewVariable[] = [];
		for (const v of variables) {
			const at = { service: v.service, name: v.name, secret: v.secret, build: v.secret && v.build };
			if (v.value) list.push({ ...at, value: v.value });
			else if (v.stored && !v.drop) list.push({ ...at, keep: true });
		}
		const git = provider !== 'github';
		return {
			project: settings.project,
			enabled,
			provider,
			repository: repository.trim(),
			...(git ? { credential, status_credential: statusCredential } : {}),
			compose_path: composePath.trim(),
			server,
			base_domain: baseDomain.trim(),
			use_wildcard: !forks && useWildcard,
			shared_site_ok: !forks && sharedSiteOK,
			forks,
			max_open: Number(maxOpen) || 0,
			max_age_days: Number(maxAge) || 0,
			memory_mb: Number(memory) || 0,
			cpus_milli: Number(cpus) || 0,
			variables: list,
			seed: server ? [] : seed,
			login_user: loginUser.trim(),
			login_password: loginUser.trim() ? loginPassword : ''
		};
	}

	async function save(e: Event) {
		e.preventDefault();
		if (!(await check())) return;
		await run('Saving the preview settings…', async () => {
			const body = input();
			// The server makes a secret for a git host it has none for: a first setup, another host or repository.
			making = body.provider !== 'github' && (!settings.configured || body.provider !== settings.provider || body.repository !== settings.repository || settings.hook?.has_secret === false);
			const out = await runAction<PreviewSettingsSaved>('previews.settings_set', body).finally(() => (making = false));
			if (gone) return;
			loginPassword = '';
			variables = rows(out);
			[maxOpen, maxAge, memory, cpus] = [out.max_open, out.max_age_days, out.memory_mb, out.cpus_milli].map(String);
			// The secret first: it is answered once, and the reload after it may fail.
			if (out.hook_secret) await show(out.hook_secret);
			await saved();
			if (gone) return;
			say(out.enabled ? 'Saved. Previews are on.' : 'Saved. Previews are off.');
			// A failed reload moves the focus to its message; the secret is what has to be acted on.
			if (out.hook_secret) await focus('pv-secret-h');
		});
	}

	async function switchOff() {
		await run('Switching previews off…', async () => {
			await runAction('previews.settings_set', { project: settings.project, enabled: false });
			if (gone) return;
			enabled = false;
			await saved();
			if (gone) return;
			// The button is gone.
			await focus('c-pv-settings-title');
			say('Previews are off. Open previews run until close or age.');
		});
	}

	async function resetHook() {
		const ok = await confirmDialog?.ask({
			title: 'Replace the webhook secret?',
			lines: ['The old secret stops working at once. The new one has to be saved at your git host.'],
			confirm: 'Replace secret',
			danger: true
		});
		if (!ok) return say('Cancelled. The secret was not replaced.');
		await run('Replacing the secret…', async () => {
			making = true;
			const out = await runAction<HookReset>('previews.hook_reset', { project: settings.project }).finally(() => (making = false));
			if (gone) return;
			say('Secret replaced. It is shown once: save it now.');
			await show(out.secret);
		});
	}

	function addVariable() {
		const name = added.name.trim();
		errors['pv-add-name'] = !name
			? 'Type the name of the variable.'
			: variables.some((v) => v.service === added.service && v.name === name)
				? `${name} is in the list already.`
				: undefined;
		if (errors['pv-add-name']) {
			say('No variable was added. Check the marked field.');
			void focus('pv-add-name');
			return;
		}
		variables.push({ service: added.service, name, value: '', secret: true, build: false, stored: false, storedSecret: false, lost: false, drop: false });
		added.name = '';
		say(`${name} added for ${added.service}. Give it a value.`);
	}
</script>

<ConfirmDialog bind:this={confirmDialog} />

<Card landmark={false} subpage id="c-pv-settings" title="Preview settings" testid="card-preview-settings">
	<div class="brk">
	{#if settings.notice}<p class="note">{settings.notice}</p>{/if}
	{#if secret}
		{#key secret}
			<OnceSecret {secret} id="pv-secret" title="Webhook secret" level={3} testid="preview-secret" {say} onhide={() => ((secret = null), say('Secret hidden. It cannot be shown again.'), void focus(settings.hook ? 'pv-hook-h' : 'c-pv-settings-title'))}>
				Save it at your git host now.
			</OnceSecret>
		{/key}
	{/if}
	{#if settings.hook}
		<h3 id="pv-hook-h" tabindex="-1">Webhook</h3>
		<p>At your git host, add a webhook with the address <code class="brk" data-testid="preview-hook">{webhookUrl(settings.hook.path)}</code> and the events for merge requests or pull requests, new commits included. GitLab: paste the secret into "Secret token" (not a signing token). Gitea or Forgejo: into "Secret". Use the https address with certificate checks (SSL verification) on: the secret travels in every delivery. If you do not have the secret, replace it.</p>
		<p>{settings.hook.has_secret ? (settings.hook.last_used_at ? `Last delivery ${absolute(settings.hook.last_used_at)}.` : 'No delivery has arrived yet.') : 'No secret is stored: save the settings again, or replace the secret.'}</p>
		<div class="actions"><button type="button" onclick={resetHook} aria-disabled={busy ? 'true' : undefined}>Replace secret</button></div>
	{/if}

	<form onsubmit={save} novalidate>
		<!-- Inert while busy: the answer refills fields, and would take what was typed meanwhile. -->
		<div inert={busy}>
		<p><label class="chk"><input type="checkbox" bind:checked={enabled} /> Previews are on</label></p>

		<fieldset class="part">
			<legend>Repository</legend>
			<div class="fcols">
			<div class="field">
				<label for="pv-provider">Git host</label>
				<select id="pv-provider" bind:value={provider} aria-invalid={errors['pv-provider'] ? 'true' : undefined} aria-describedby={errors['pv-provider'] ? 'pv-provider-error' : undefined}>
					{#if !provider}<option value="">Choose one</option>{/if}
					<option value="github">GitHub</option>
					<option value="gitlab">GitLab</option>
					<option value="gitea">Gitea or Forgejo</option>
				</select>
				{#if errors['pv-provider']}<p id="pv-provider-error" class="error">{errors['pv-provider']}</p>{/if}
			</div>
			<Field id="pv-repository" label="Repository" hint={provider === 'github' ? 'https://github.com/owner/name, or owner/name.' : 'https://host/owner/name.'} error={errors['pv-repository']} bind:value={repository} />
			{#if provider === 'github'}
				<p class="hint">The GitHub App fetches and reports. An app connected before previews existed needs the permission Pull requests (read) and the event Pull request, and each installation has to accept it.</p>
			{:else}
				<p class="hint">A bot with an ordinary name is not recognised as one here.</p>
				{#each [['pv-credential', 'Token that fetches'], ['pv-status', 'Token that sends commit statuses (another one)']] as [id, label] (id)}
					<div class="field">
						<label for={id}>{label}</label>
						<select {id} aria-invalid={errors[id] ? 'true' : undefined} aria-describedby={errors[id] ? `${id}-error` : undefined} value={id === 'pv-credential' ? credential : statusCredential} onchange={(e) => (id === 'pv-credential' ? (credential = e.currentTarget.value) : (statusCredential = e.currentTarget.value))}>
							<option value="">None</option>
							{#each tokens as t (t.name)}<option value={t.name}>{t.name}</option>{/each}
						</select>
						{#if errors[id]}<p id="{id}-error" class="error">{errors[id]}</p>{/if}
					</div>
				{/each}
			{/if}
			<Field id="pv-compose" label="Compose file (optional)" hint="Its path in the repository. Empty: the project's services as they are." error={errors['pv-compose']} bind:value={composePath} />
		</div></fieldset>

		<fieldset class="part">
			<legend>Where and at which address</legend>
			<div class="fcols">
			<div class="field">
				<label for="pv-server">Server</label>
				<select id="pv-server" bind:value={server} aria-invalid={errors['pv-server'] ? 'true' : undefined} aria-describedby={errors['pv-server'] ? 'pv-server-error' : undefined}>
					<option value="">This server</option>
					{#each [...new Set([...servers, ...(server ? [server] : [])])] as name (name)}<option value={name}>{name}</option>{/each}
				</select>
				{#if errors['pv-server']}<p id="pv-server-error" class="error">{errors['pv-server']}</p>{/if}
			</div>
			<Field id="pv-domain" label="Domain for previews" hint="For example preview.example.com. Its DNS needs a wildcard record to the server." error={errors['pv-domain']} bind:value={baseDomain} />
			<p><label class="chk"><input type="checkbox" bind:checked={forks} /> Previews for pull requests from forks and bots, each approved by an administrator</label></p>
			{#if forks}
				<p class="hint">Forks need an enrolled server that holds nothing but previews. ServerDock cannot see containers on that server that it did not start. A stranger's code would run beside them, and previews of your own branches there run beside forks' code.</p>
			{:else}
				<p><label class="chk"><input type="checkbox" bind:checked={useWildcard} /> Use the stored wildcard certificate of that domain</label></p>
				<p class="hint">Without it each name gets a certificate of its own, which counts toward Let's Encrypt's weekly limit.</p>
				<p><label class="chk"><input type="checkbox" bind:checked={sharedSiteOK} /> I accept that code in a preview can read and set cookies of the panel or an app under the same domain</label></p>
				<p class="hint">Only needed when the domain is shared. A domain of its own avoids it.</p>
			{/if}
		</div></fieldset>

		<fieldset class="part">
			<legend>Limits</legend>
			<div class="fcols">
			<Field id="pv-max" label="Previews open at once (1 to 20)" inputmode="numeric" error={errors['pv-max']} bind:value={maxOpen} />
			<Field id="pv-age" label="Days after the last push before removal (1 to 90)" inputmode="numeric" error={errors['pv-age']} bind:value={maxAge} />
			<Field id="pv-memory" label="Memory per container, MB (64 to 65536)" inputmode="numeric" error={errors['pv-memory']} bind:value={memory} />
			<Field id="pv-cpus" label="Processor per container, thousandths of a core (50 to 64000, in steps of 50)" inputmode="numeric" error={errors['pv-cpus']} bind:value={cpus} />
			<p data-testid="preview-need">
				{maxOpen} previews × {services.length} {services.length === 1 ? 'service' : 'services'} × {memory} MB: up to {size(need)}.{#if have}{' '}This server has {size(have)}.{/if}
				{#if have && need > have}{' '}<strong>That is more than it has.</strong>{/if}
			</p>
			{#if settings.preview_memory_mb}
				<p data-testid="preview-memory">As saved, one preview may use up to {settings.preview_memory_mb} MB in all, counting the least each database needs.{#if seed.length && have && settings.preview_memory_mb + 400 > have}{' '}<strong>With 400 MB kept free for the server, that is too much for a copy of data.</strong>{/if}</p>
			{/if}
		</div></fieldset>

		<fieldset class="part">
			<legend>Variables of previews</legend>
			<div class="fcols">
			<p class="hint">No value of the project is copied. A variable left empty is not set. A secret is never given to a fork. Write {'{{db.NAME}}'} for a variable of the preview's own database service db.</p>
			<p>Commands are copied: put no secret in them.</p>
			{#each variables as v (`${v.service}\n${v.name}`)}
				{const vid = $derived(`pv-v-${v.service}-${v.name}`)}
				{const locked = $derived(v.storedSecret && v.stored && !v.value)}
				<div class="field" role="group" aria-label="{v.name} of {v.service}">
					<p class="brk"><strong>{v.name}</strong> of {v.service}{#if v.lost}: <StatusIcon name="warn" /> the stored value was lost with the master key, give it again{:else if v.stored}: a value is stored{/if}</p>
					<label for="pv-v-{v.service}-{v.name}">Value of {v.name} ({v.service})</label>
					<input id={vid} type={v.secret ? 'password' : 'text'} autocomplete="off" data-1p-ignore data-lpignore="true" bind:value={v.value} aria-invalid={errors[vid] ? 'true' : undefined} aria-describedby={errors[vid] ? `${vid}-error` : undefined} />
					{#if errors[vid]}<p id="{vid}-error" class="error">{errors[vid]}</p>{/if}
					<label class="chk"><input type="checkbox" bind:checked={v.secret} disabled={locked} aria-describedby={locked ? `${vid}-why` : undefined} /> Secret<span class="sr"> ({v.name}, {v.service})</span></label>
					{#if locked}<p class="hint" id="{vid}-why">Stored as a secret. Type a new value to change that.</p>{/if}
					{#if v.secret}<label class="chk"><input type="checkbox" bind:checked={v.build} /> Also for builds<span class="sr"> ({v.name}, {v.service})</span></label>{/if}
					{#if v.stored}<label class="chk"><input type="checkbox" bind:checked={v.drop} /> Remove the stored value<span class="sr"> ({v.name}, {v.service})</span></label>{/if}
				</div>
			{:else}
				<p>The project uses no variable.</p>
			{/each}
			{#if services.length}
				<div class="field">
					<label for="pv-add-service">Another variable, for</label>
					<select id="pv-add-service" bind:value={added.service}>
						{#each services as s (s.name)}<option value={s.name}>{s.name}</option>{/each}
					</select>
				</div>
				<Field id="pv-add-name" label="Its name" error={errors['pv-add-name']} bind:value={added.name} />
				<div class="actions"><button type="button" onclick={addVariable}>Add variable</button></div>
			{/if}
			{#if files.length}<p>Config files are not copied, because they often hold credentials: {files.join(', ')}.</p>{/if}
		</div></fieldset>

		{#if databases.length}
			<fieldset class="part">
				<legend>Database data</legend>
				<div class="fcols">
				<p class="hint">A preview's database starts empty.</p>
				{#if server}
					<p class="hint">A copy of production's data is only possible on this server.</p>
				{:else}
					{#each databases as d (d.name)}
						<p><label class="chk"><input type="checkbox" value={d.name} bind:group={seed} /> Start {d.name} with the newest backup that was read back</label></p>
					{/each}
					<p class="hint">Everyone who can push a branch can read this data. The app may write to real customers, for example by e-mail. A copy needs a login.</p>
				{/if}
			</div></fieldset>
		{/if}

		<fieldset class="part">
			<legend>Login</legend>
			<div class="fcols">
			<p class="hint">For addresses whose service has no login of its own. Recommended.</p>
			<Field id="pv-user" label="User name (empty: no login)" bind:value={loginUser} autocomplete="off" error={errors['pv-user']} />
			<Field id="pv-password" label="Password" type="password" noManager hint={settings.login_user ? 'Leave empty to keep the stored one.' : undefined} error={errors['pv-password']} bind:value={loginPassword} />
			{#if unprotected}<p data-testid="preview-open"><StatusIcon name="warn" /> Without a login, previews are open to everyone who knows the address. On a public repository the status on the commit links to the preview, so anyone can open it.</p>{/if}
		</div></fieldset>

		</div>

		<div class="actions">
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save settings</button>
			{#if settings.configured && settings.enabled}<button type="button" onclick={switchOff} aria-disabled={busy ? 'true' : undefined}>Switch previews off</button>{/if}
		</div>
	</form>
	</div>
</Card>

<style>
	/* The name of a part stands at the left of its fields where there is room, and over them on a phone. */
	.part {
		display: flow-root;
		margin: 0;
		padding: 1.25rem 0 0.25rem;
		border: 0;
		border-top: 1px solid var(--line);
		border-radius: 0;
	}
	.part legend {
		padding: 0;
	}
	.part .fcols :global(p) {
		margin-top: 0;
	}
	/* What a tick means stands under its words. */
	.part p:has(.chk) {
		margin-bottom: 0;
	}
	.part p:has(.chk) + .hint {
		margin-bottom: 0.75rem;
		padding-left: 1.75rem;
	}
	@media (min-width: 62rem) {
		.part legend {
			float: left;
			width: 12rem;
		}
		.part .fcols {
			margin-left: 14rem;
		}
	}
	@media (max-width: 61.99rem) {
		.part legend {
			float: left;
			width: 100%;
			margin-bottom: 0.75rem;
		}
		.part .fcols {
			clear: both;
		}
	}
</style>
