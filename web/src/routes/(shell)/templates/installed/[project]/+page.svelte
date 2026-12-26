<script lang="ts">
	// A project that came from a template (plan 0044, E): claim its first account, and update it.
	import { page } from '$app/state';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, Cancelled, changedSince, runAction, setStepUpHandler, withStepUp } from '../../../../../lib/api';
	import Alerts from '../../../../../lib/Alerts.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../lib/ConfirmDialog.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import StepUpDialog from '../../../../../lib/StepUpDialog.svelte';
	import { choiceWords, settingWords } from '../../../../../lib/databases';
	import { takeListNotice } from '../../../../../lib/flow.svelte';
	import { deployWords, lines, serviceWords, type TemplateStatus, type UpdateCheck, type UpdateOutput } from '../../../../../lib/templates';

	const project = $derived(page.params.project!);
	let info: TemplateStatus | undefined = $state();
	let check: UpdateCheck | undefined = $state();
	let choices: Record<string, string> = $state({});
	let deployNow = $state(true);
	let alert: string | null = $state(null);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let status = $state('');
	let busy = $state(false);
	let asking = '';

	const web = $derived(info?.states.find((x) => x.service === info?.web));
	const unclaimed = $derived(info?.account === 'unclaimed' || info?.account === 'closing');
	const short = (service: string) => service.slice(service.indexOf('/') + 1);
	const changes = $derived((check?.services ?? []).flatMap((s) => s.changes.map((c) => ({ ...c, name: short(s.service), ref: s.service, key: `${short(s.service)}-${c.setting}` }))));
	const choosable = $derived(changes.filter((c) => c.options?.length));

	const load = () => runAction<TemplateStatus>('templates.status', { project }).then((s) => (info = s));
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(asking, 'Confirm'));
		status = takeListNotice().message;
		load().catch((err) => (alert = err instanceof ApiError ? err.message : 'The project could not be read.'));
	});
	onDestroy(() => setStepUpHandler(undefined));

	async function run(working: string, what: () => Promise<void>) {
		if (busy) return;
		busy = true;
		alert = null;
		status = working;
		try {
			await what();
		} catch (err) {
			status = '';
			if (err instanceof Cancelled) {
				status = 'Cancelled. Nothing was changed.';
				return;
			}
			alert = err instanceof ApiError ? err.message : 'That did not work.';
			await tick();
			alerts?.focus();
		} finally {
			busy = false;
		}
	}
	const focus = async (id: string) => {
		await tick();
		document.getElementById(id)?.focus();
	};

	const refresh = () =>
		run('Checking…', async () => {
			await load();
			status = `Checked. ${(info?.states ?? []).map((x) => `${x.service}: ${deployWords(x)}`).join('. ')}.`;
		});

	const retry = () =>
		run('Changing the password…', async () => {
			asking = `to change the default password of ${project}`;
			const out = await withStepUp(() => runAction<{ notice: string }>('templates.claimed', { project }));
			await load();
			status = out.notice;
			await focus('account-title');
		});

	async function claim(why?: string) {
		if (busy) return;
		const address = web?.domain;
		const at = address ? ` at https://${address}` : '';
		const yes = await confirm!.ask({
			title: `Claim ${project}?`,
			lines: [...(why ? [why] : []), `Have you made your account${at}?`, info?.closes_signup ? 'Sign-up then closes for everyone: nobody else can make an account.' : `${project} can then be opened to others without a site login.`],
			confirm: `Claim ${project}`
		});
		if (!yes) return;
		let stale = '';
		await run('Saving…', async () => {
			asking = `to confirm that the first account of ${project} is yours`;
			const out = await withStepUp(() => runAction<{ account: string; notice: string }>('templates.claimed', { project, address })).catch((e) => {
				stale = changedSince(e);
				throw e;
			});
			await load();
			status = `${out.account === 'closing' ? '' : 'The account is claimed. '}${out.notice}`;
			await focus('account-title');
		});
		if (!stale) return;
		await load();
		await claim(stale);
	}

	const look = () =>
		run('Checking…', async () => {
			check = await runAction<UpdateCheck>('templates.update_check', { project });
			choices = Object.fromEntries((check.services ?? []).flatMap((s) => s.changes.filter((c) => c.options?.length && c.kind !== 'conflict').map((c) => [`${short(s.service)}-${c.setting}`, 'keep'])));
			status = check.refused ? 'This update cannot be made yet.' : !check.ok ? 'The template cannot be applied.' : changes.length === 0 ? (check.new_images.length ? 'No setting differs; there is another tested build of an image.' : 'No setting differs from the template.') : `${changes.length} ${changes.length === 1 ? 'setting differs' : 'settings differ'}.`;
			await focus('update-result');
		});

	const update = () =>
		run('Updating…', async () => {
			const open = choosable.find((c) => !choices[c.key]);
			if (open) {
				alert = `Choose what to keep for ${open.name}, ${settingWords(open.setting)}. Nothing was changed.`;
				status = '';
				await focus(`u-${open.key}-${open.options![0]}`);
				return;
			}
			asking = `to update ${project}`;
			const out = await withStepUp(() =>
				runAction<UpdateOutput>('templates.update', { project, digest: check!.digest, deploy: deployNow, choices: choosable.map((c) => ({ service: c.name, setting: c.setting, use: choices[c.key] })) })
			);
			check = undefined;
			await load();
			status = [out.notice, ...out.services.map(serviceWords)].filter(Boolean).join(' ');
			await focus('update-title');
		});

	const backUp = (service: string) =>
		run('Queueing the backup…', async () => {
			const out = await withStepUp(() => runAction<{ job: number }>('backups.run', { service }));
			status = `Backup of ${service} queued (job ${out.job}). Wait until its page says Verified before you update.`;
		});
</script>

<svelte:head>
	<title>{project} · Templates · ServerDock</title>
</svelte:head>

<nav aria-label="Breadcrumb"><ol class="crumbs"><li><a href="/templates">Templates</a></li><li aria-current="page">{project}</li></ol></nav>
<div class="head">
	<div>
		<PageHeading>{project}</PageHeading>
		{#if info}<p class="sub">{info.name ?? info.template}, installed from a template</p>{/if}
	</div>
	<div class="actions"><a class="primary" href="/projects/{project}">Open project</a></div>
</div>

<Alerts error={alert} {status} bind:this={alerts} />

{#if info}
	<div class="duo">
		<Card id="state" title="What runs" subpage>
			{#each info.missing as m (m)}<p><strong>Not finished:</strong> {m}</p>{/each}
			{#if info.missing.length}<p>Pressing Install again will not finish it: <a href="/services">delete the project's services</a> and install again.</p>{/if}
			<ul class="rows" role="list">
				{#each info.states as x (x.service)}
					<li><div>
						<a href="/services/{x.service}">{x.service}</a>: {deployWords(x)}.
						{#if x.domain}Address: <a href="https://{x.domain}" rel="noreferrer">https://{x.domain}</a>.{:else if x.service === info.web}No domain yet: <a href="/services/{x.service}/domains/new">add one<span class="sr"> to {x.service}</span></a>.{/if}
						{#if x.login}Site login in front: <code>{x.login}</code>.{/if}
					</div></li>
				{:else}
					<li><div>No service is there.</div></li>
				{/each}
			</ul>
			<div class="actions"><button type="button" onclick={refresh} aria-disabled={busy ? 'true' : undefined}>Check again</button></div>
		</Card>
		<Card id="account" title="The first account" subpage>
			{#each lines(info.note ?? '') as l, n (n)}<p>{l}</p>{/each}
			{#if info.password_step}
				<p><strong>ServerDock is changing the default password.</strong> Until that is proven the app gets no domain and no port.</p>
				{#if info.password_step === 'waiting'}
					<p>It happens after the first healthy deploy of {info.web}.</p>
				{:else if info.password_step === 'changing'}
					<p>Changing it now.</p>
				{:else}
					<p>{info.password_note ? `The last try did not finish: ${info.password_note}` : 'Not done yet.'}</p>
					<div class="actions"><button type="button" class="primary" onclick={retry} aria-disabled={busy ? 'true' : undefined}>Try again</button></div>
				{/if}
			{:else if info.account === 'closing'}
				<p><strong>Sign-up is closing.</strong> The site login stays until the deploy of {info.web} has succeeded.</p>
				{#if web?.deploy === 'failed'}<p>The deploy failed. Look at <a href="/services/{info.web}/deploys">its deploys</a>, then press again.</p>{/if}
				<div class="actions"><button type="button" class="primary" onclick={() => claim()} aria-disabled={busy ? 'true' : undefined}>Try again</button></div>
			{:else if info.account === 'unclaimed'}
				<p><strong>Not claimed yet.</strong> Until then the project gets no open port, and no domain without a site login.</p>
				{#if info.web && !web?.domain}
					<p>No address yet: <a href="/services/{info.web}/domains/new">add a domain</a> first. Nobody can have made an account without one.</p>
				{:else if info.web && !web?.live}
					<p>{info.web} is not running yet: <a href="/services/{info.web}">deploy it</a> first.</p>
				{:else}
					{#if web}
						<ol>
							<li>Open <a href="https://{web.domain}" rel="noreferrer">https://{web.domain}</a>.</li>
							{#if web.login}<li>Sign in to the site login as <code>{web.login}</code> with the password you chose. Lost it? <a href="/services/{web.service}/domains">Set a new one</a>.</li>{/if}
							<li>Make your account.</li>
							<li>Come back here and press the button.</li>
						</ol>
					{/if}
					<div class="actions"><button type="button" class="primary" onclick={() => claim()} aria-disabled={busy ? 'true' : undefined}>The account is claimed</button></div>
				{/if}
			{:else if info.account === 'claimed'}
				<p>Claimed.{#if web?.login}{' '}The site login stays until you remove it on <a href="/services/{web.service}/domains">{web.service}</a>.{/if} A Compose file of your own applied to this project makes it an ordinary stack.</p>
			{:else if info.web}
				<p>Reveal the password under <a href="/services/{info.web}/environment">the variables of {info.web}</a>.</p>
			{/if}
		</Card>
		<Card id="update" title="Update" subpage>
			{#if !info.available}
				<p>This template left the catalog: no more updates come. The app goes on running.</p>
			{:else}
				<p>Installed: version {info.installed} of the template. This ServerDock has version {info.available}.</p>
				<div class="actions">
					<button type="button" onclick={look} aria-disabled={busy || unclaimed ? 'true' : undefined} aria-describedby={unclaimed ? 'claim-first' : undefined}>Check for changes</button>
				</div>
				{#if unclaimed}<p class="hint" id="claim-first">Claim the first account before updating.</p>{/if}
			{/if}
			{#if check}
				<h3 id="update-result" tabindex="-1">{check.refused || !check.ok ? 'Cannot update' : 'What the update changes'}</h3>
				{#if check.refused}<p>{check.refused}</p>{/if}
				{#each check.new_images as x (x)}<p>{x} has another tested build of the same tag: updating deploys it.</p>{/each}
				<ul class="rows" role="list">
					{#each check.problems as p, n (n)}<li><div><code>{p.path}</code>: {p.reason}</div></li>{/each}
					{#each changes as c (c.key)}
						<li><div>
							{#snippet values()}{#if c.secret}{c.note}{:else}on the app: <code>{c.app || 'not set'}</code>, in the template: <code>{c.file || 'not set'}</code>. {c.note}{/if}{/snippet}
							{#if c.options?.length}
								<fieldset aria-describedby="v-{c.key}">
									<legend>{c.ref}, {settingWords(c.setting)}: choose</legend>
									<p id="v-{c.key}">{@render values()}</p>
									{#each c.options as use (use)}
										<label class="chk"><input type="radio" id="u-{c.key}-{use}" name="u-{c.key}" value={use} bind:group={choices[c.key]} /> {choiceWords(c.setting, use, c.note, true)}</label>
									{/each}
								</fieldset>
							{:else}
								<strong>{c.ref}, {settingWords(c.setting)}</strong>: {c.kind === 'change' ? "the template's value is used" : 'stays as it is'}. {@render values()}
							{/if}
						</div></li>
					{/each}
				</ul>
				{#if check.ok && !check.refused}
					{#if check.databases.length}
						<p>Back up before you update:</p>
						<ul class="rows" role="list">
							{#each check.databases as d (d)}
								<li><div><a href="/databases/{d}">{d}</a> <button type="button" onclick={() => backUp(d)} aria-disabled={busy ? 'true' : undefined}>Back up now<span class="sr"> {d}</span></button></div></li>
							{/each}
						</ul>
					{/if}
					<label class="chk"><input type="checkbox" bind:checked={deployNow} /> Deploy what changed</label>
					<div class="actions">
						<button type="button" class="primary" onclick={update} aria-disabled={busy ? 'true' : undefined}>Update</button>
					</div>
				{/if}
			{/if}
		</Card>
	</div>
{/if}

<StepUpDialog bind:this={stepUp} />
<ConfirmDialog bind:this={confirm} />

<style>
	h3 {
		font-size: 1rem;
		margin: 1rem 0 0.25rem;
	}
	fieldset {
		margin: 0.25rem 0;
		min-width: 0;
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
	.rows li > div {
		grid-column: 1 / -1;
	}
	ol {
		padding-inline-start: 1.25rem;
	}
	/* A note can hold a long variable name: it breaks instead of widening the page. */
	p,
	li,
	code,
	a {
		overflow-wrap: anywhere;
	}
</style>
