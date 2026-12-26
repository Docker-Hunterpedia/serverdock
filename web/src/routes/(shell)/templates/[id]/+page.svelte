<script lang="ts">
	// Install one template (plan 0044, E). An app whose first account is nobody's yet gets a site login before its address.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, runAction, setStepUpHandler, withStepUp } from '../../../../lib/api';
	import AppIcon from '../../../../lib/AppIcon.svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Card from '../../../../lib/Card.svelte';
	import Field from '../../../../lib/Field.svelte';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import PasswordField from '../../../../lib/PasswordField.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import { copyText } from '../../../../lib/copy';
	import { listNotice } from '../../../../lib/flow.svelte';
	import { ACCOUNT_WORDS, lines, newPassword, serviceWords, type InstallInput, type InstallOutput, type Template } from '../../../../lib/templates';

	let template: Template | undefined = $state();
	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let status = $state('');
	// The project an install left unfinished.
	let unfinished = $state('');
	let busy = $state(false);

	let project = $state('');
	let domain = $state('');
	let user = $state('owner');
	let password = $state('');
	let deployNow = $state(true);
	let errors: Record<string, string> = $state({});
	// Such an app gets no address until ServerDock changed its password.
	const later = $derived(template?.first_account.kind === 'default_password');
	const closed = $derived(!later && template?.first_account.kind !== 'generated');
	const needsLogin = $derived(closed && (template?.needs.https || domain.trim() !== ''));

	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(`to install ${template?.name} as ${project.trim()}`, 'Install'));
		runAction<Template>('templates.get', { template: page.params.id! }).then(
			(t) => {
				template = t;
				project = page.url.searchParams.get('project') || t.id;
			},
			(err) => (alert = err instanceof ApiError ? err.message : 'The template could not be read.')
		);
	});
	onDestroy(() => setStepUpHandler(undefined));

	function generate() {
		password = newPassword();
		status = 'Password generated. Copy it now: it is not shown again after you leave.';
	}
	async function copy() {
		status = '';
		await tick(); // the same words again are announced again
		if (!password) return void (status = 'No password yet: generate or type one first.');
		status = (await copyText(password)) ? 'Password copied.' : 'The password could not be copied: use Show and copy it by hand.';
	}

	async function install(e: SubmitEvent) {
		e.preventDefault();
		if (busy || !template) return;
		const errs: Record<string, string> = {};
		if (!/^[a-z][a-z0-9]*(-[a-z0-9]+)*$/.test(project.trim()) || project.trim().length > 30) errs.project = 'A lowercase letter first, then lowercase letters, digits and single hyphens (30 at most).';
		if (template.needs.https && !domain.trim()) errs.domain = `${template.name} needs HTTPS, so give its address.`;
		if (needsLogin && !user.trim()) errs.user = 'Give the login a name.';
		if (needsLogin && password.length < 8) errs.password = 'At least 8 characters, or generate one.';
		errors = errs;
		const bad = Object.keys(errs);
		if (bad.length) {
			alert = `${bad.length} ${bad.length === 1 ? 'problem' : 'problems'}. Nothing was installed.`;
			links = bad.map((k) => ({ id: `t-${k}`, text: errs[k] }));
			await tick();
			alerts?.focus();
			return;
		}
		busy = true;
		alert = null;
		links = [];
		unfinished = '';
		status = 'Installing…';
		try {
			const input: InstallInput = { template: template.id, project: project.trim(), deploy: deployNow };
			if (domain.trim()) input.domain = domain.trim();
			if (needsLogin) {
				input.login_user = user.trim();
				input.login_password = password;
			}
			const out = await withStepUp(() => runAction<InstallOutput>('templates.install', input));
			password = '';
			listNotice.message = [`${template.name} installed in ${out.project}. ${out.notice}`, ...out.services.map(serviceWords)].filter(Boolean).join(' ');
			await goto(`/templates/installed/${out.project}`);
		} catch (err) {
			status = '';
			if (err instanceof Cancelled) {
				status = 'Cancelled. Nothing was installed.';
				return;
			}
			alert = err instanceof ApiError ? err.message : 'The template could not be installed.';
			if (err instanceof ApiError && err.code === 'install_unfinished') unfinished = project.trim();
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}
</script>

<svelte:head>
	<title>{template?.name ?? 'Template'} · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/templates">Templates</a></li><li aria-current="page">{template?.name ?? '…'}</li></ol></nav>
<div class="head">
	{#if template}<AppIcon id={template.id} name={template.name} logo={template.logo} />{/if}
	<div class="t">
		<PageHeading>{template ? `Install ${template.name}` : 'Install a template'}</PageHeading>
		{#if template}<p class="sub">{template.summary}</p>{/if}
	</div>
	{#if template}
		<div class="actions">
			{#if template.homepage}<a class="button" href={template.homepage} target="_blank" rel="noopener noreferrer">Website<span class="sr"> (opens in a new tab)</span></a>{/if}
			{#if template.source}<a class="button" href={template.source} target="_blank" rel="noopener noreferrer">Source<span class="sr"> code (opens in a new tab)</span></a>{/if}
		</div>
	{/if}
</div>

<Alerts error={alert} {links} {status} bind:this={alerts} />
{#if unfinished}<p><a href="/templates/installed/{unfinished}">Open {unfinished}</a> to see what is missing.</p>{/if}

{#if template}
	<div class="duo">
		<Card id="install" title="Your new project">
			<form onsubmit={install} novalidate>
				<Field id="t-project" label="New project's name" bind:value={project} error={errors.project} autocomplete="off" />
				{#if later}<p class="hint">Add a domain on the project's service after ServerDock has changed the default password.</p>{:else}<Field id="t-domain" label={template.needs.https ? 'Domain' : 'Domain (optional)'} bind:value={domain} error={errors.domain} autocomplete="off" hint={template.needs.https ? 'Point its DNS record at this server first.' : 'Without one the app has no public address yet; add one later on the service page.'} />{/if}
				{#if needsLogin}
					<fieldset>
						<legend>Site login in front of the app</legend>
						<p class="hint">Only who has this name and password reaches the app, until the first account is yours.</p>
						<Field id="t-user" label="Login name" bind:value={user} error={errors.user} autocomplete="off" />
						<PasswordField id="t-password" label="Login password" bind:value={password} error={errors.password} autocomplete="new-password" />
						<div class="actions">
							<button type="button" onclick={generate}>Generate a password</button>
							<button type="button" onclick={copy} aria-disabled={password ? undefined : 'true'}>Copy the password</button>
						</div>
					</fieldset>
				{/if}
				<label class="chk"><input type="checkbox" bind:checked={deployNow} /> Deploy now</label>
				{#if needsLogin}<p class="hint" id="t-copy-first">Copy the password before you press Install; it is not shown again.</p>{/if}
				<p class="hint">Your next step is a fresh authenticator code, because a template sets storage and variables.</p>
				<div class="actions">
					<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined} aria-describedby={needsLogin ? 't-copy-first' : undefined}>{busy ? 'Installing…' : `Install ${template.name}`}</button>
					<a class="button" href="/templates">Cancel</a>
				</div>
			</form>
		</Card>
		<div>
			<Card id="about" title="What you get">
				<dl class="srows">
					{#each template.images as i (i.service)}<div><dt>{i.service}</dt><dd><code>{i.image}</code></dd></div>{/each}
					{#if template.databases?.length}<div><dt>Database</dt><dd>{template.databases.map((d) => `${d.service} (${d.engine}), with database backups`).join(', ')}</dd></div>{/if}
					<div><dt>Volumes</dt><dd>{template.volumes?.join(', ') || 'None'}</dd></div>
					{#if template.generated?.length}<div><dt>Made for you</dt><dd>{#each template.generated as g (g)}<code>{g}</code>{' '}{/each}</dd></div>{/if}
					{#if template.needs.memory_mb}<div><dt>Memory</dt><dd>About {template.needs.memory_mb} MB when we tried it: much of a 1 GB server.</dd></div>{/if}
					<div><dt>Domain</dt><dd>{template.needs.https ? 'Needed, because the app works only with HTTPS.' : 'Not needed to install.'}</dd></div>
					{#if template.licence}<div><dt>Licence</dt><dd>{template.licence}</dd></div>{/if}
					<div><dt>Tested</dt><dd>{template.origin === 'serverdock' ? 'By ServerDock, with exactly these versions.' : 'Not by ServerDock. It comes from a public template collection.'}</dd></div>
				</dl>
				{#if template.docs?.length}<details class="more">
					<summary>{template.origin === 'serverdock' ? "Written from the project's own pages" : 'Documentation'}</summary>
					<ul class="docs">{#each template.docs as d (d)}<li><a href={d} rel="noreferrer">{d}</a></li>{/each}</ul>
				</details>{/if}
			</Card>
			<Card id="account" title="The first account">
				{#if template.origin === 'serverdock'}<p>{ACCOUNT_WORDS[template.first_account.kind]}</p>{/if}
				{#each lines(template.first_account.note) as l, n (n)}<p>{l}</p>{/each}
			</Card>
		</div>
	</div>
{/if}

<StepUpDialog bind:this={stepUp} />

<style>
	.t {
		flex: 1 1 16rem;
		min-width: 0;
	}
	fieldset {
		margin: 0 0 1rem;
		min-width: 0;
	}
	legend {
		font-weight: 600;
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		font-weight: 600;
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.srows {
		margin: 0;
	}
	details {
		margin: 1rem 0 0;
	}
	.docs {
		margin: 0;
		padding-left: 1.125rem;
	}
	/* A link on its own line is a target of its own: 24 px at least. */
	.docs a {
		display: inline-block;
		min-height: 1.5rem;
	}
	p,
	dd,
	code,
	a {
		overflow-wrap: anywhere;
	}
</style>
