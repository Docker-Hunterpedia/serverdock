<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	// ShieldDock > App dependencies (plan 0061): off until an administrator switches it on for
	// an app. No polling: Refresh shows what a queued check found.
	import { onDestroy, onMount, tick } from 'svelte';
	import { me } from '../../../../lib/me.svelte';
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import GuardShell from '../../../../lib/GuardShell.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import { copyText } from '../../../../lib/copy';
	import { docUrl } from '../../../../lib/site';
	import { absolute } from '../../../../lib/time';
	import { DEP_WORDS, depCheck, depFindings, depProblems, depQuestion, depSet, depStatus, type DepApp, type DepFindings } from '../../../../lib/security';

	let shell: GuardShell | undefined = $state();
	let dialog: ConfirmDialog | undefined = $state();
	let detail: Dialog | undefined = $state();
	let apps: DepApp[] | undefined = $state();
	let open: DepFindings | undefined = $state();
	let copied = $state('');
	let failed = $state(false);
	let busy = $state(false);
	let ctrl: AbortController | undefined;
	const admin = $derived(me.role !== 'member');

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const r = await depStatus(c.signal);
			if (c !== ctrl) return;
			apps = r.apps;
			failed = false;
			if (announce) await shell?.say('Updated.');
		} catch (e) {
			if (c !== ctrl) return;
			failed = true;
			await shell?.fail(e, 'Could not read the apps.');
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	/** A focus that a change lost goes back to the row: to the pressed button, or the row's first. An error keeps it. */
	async function run(change: () => Promise<unknown>, done: string, from: HTMLElement) {
		if (busy) return;
		const row = from.closest('tr, li');
		busy = true;
		try {
			await change();
			await load();
			await shell?.say(done);
		} catch (e) {
			await load();
			await shell?.fail(e, 'Nothing was changed.', 'the page shows what is saved');
		} finally {
			busy = false;
			await tick();
			if (document.activeElement === document.body) (from.isConnected ? from : (row?.querySelector('button') ?? document.getElementById('apps-title')))?.focus();
		}
	}
	// The dialog that switches a check on: what is sent, and what stays here.
	let consent: Dialog | undefined = $state();
	let asking: DepApp | undefined = $state();
	let asker: HTMLElement | undefined;
	let never = $state('');

	function turnOn(a: DepApp, from: HTMLElement) {
		if (busy) return;
		asking = a;
		asker = from;
		never = (a.never_send ?? []).join(' ');
		consent?.open();
	}
	async function confirmOn(e: SubmitEvent) {
		e.preventDefault();
		const a = asking!;
		const names = never.split(/[\s,]+/).filter(Boolean);
		consent?.close();
		await run(() => depSet(a.service, true, names), `${a.service}: the check is on. The first check was queued.`, asker!);
	}
	async function turnOff(a: DepApp, from: HTMLElement) {
		if (busy) return;
		const ok = await dialog?.ask({ title: `Stop checking ${a.service}?`, lines: ['The stored list of packages and what was found are deleted. What was already sent cannot be taken back.'], confirm: 'Turn off' });
		if (ok) await run(() => depSet(a.service, false), `${a.service} is not checked any more.`, from);
	}
	const checkNow = (a: DepApp, from: HTMLElement) => run(() => depCheck(a.service), `${a.service}: a check was queued. Use Refresh to see its result.`, from);

	async function show(a: DepApp) {
		copied = '';
		try {
			open = await depFindings(a.service);
			detail?.open();
		} catch (e) {
			await shell?.fail(e, 'Could not read what was found.');
		}
	}
	async function copy() {
		copied = (await copyText(depQuestion(open!.items))) ? 'Copied. Paste it into your AI tool.' : 'Could not copy. Select the text and copy it yourself.';
	}
	const severity = (s: string | undefined) => (s ? s[0].toUpperCase() + s.slice(1) : 'Not rated');
</script>

<svelte:head><title>App dependencies · ShieldDock · ServerDock</title></svelte:head>

<ConfirmDialog bind:this={dialog} />

<Dialog bind:this={consent} title={asking ? `Check the dependencies of ${asking.service}?` : ''} headingFirst onclose={() => (asking = undefined)}>
	{#if asking}
		<form onsubmit={confirmOn}>
			<p>The names and versions of this app’s dependencies are sent to OSV.dev, a public database run by Google: now, after each deploy and once a day.</p>
			<p>If the app’s folder has no lock file, the one at the root of the repository is used. It can hold the packages of other apps in the repository, and those are sent too.</p>
			<p>This includes names of private packages if they are in the lock file. Google also sees this server’s address. Your code, variables and logs are not sent.</p>
			<p>pnpm, Yarn 2 and later, requirements.txt, Poetry and go.mod files do not always say where a package comes from, so private names in them can be sent. For a Go app, private modules on other hosts or owners are sent. <b>If this app uses private packages in such a file and their names must stay secret, leave this off.</b></p>
			<div class="field">
				<label for="never-send">Never send names that begin with (optional)</label>
				<input id="never-send" type="text" autocomplete="off" autocapitalize="off" spellcheck="false" bind:value={never} aria-describedby="never-send-h" />
				<p class="hint" id="never-send-h">For example <code>@acme/</code> or <code>git.acme.test/</code>. Separate several with spaces. These packages are counted as not checked.</p>
			</div>
			<p>What was sent cannot be taken back.</p>
			<div class="actions end">
				<button type="button" onclick={() => consent?.close()}>Cancel</button>
				<button type="submit" class="primary">Turn on and send names</button>
			</div>
		</form>
	{/if}
</Dialog>

<GuardShell bind:this={shell} title="App dependencies" sub="Known security problems in the packages your apps use." guide={{ href: docUrl('guides/app-dependencies/'), about: 'app dependencies' }} onrefresh={() => load(true)}>
	<Card id="about" title="How this works" landmark={false}>
		<p>For an app you switch on, ServerDock reads its lock file (the file that lists the exact versions) and sends the <b>names and versions of its packages</b> to <b>OSV.dev</b>, a public database run by Google. Your code, variables and logs are not sent.</p>
		<p class="note">Off until an administrator switches it on, app by app. “No known problems” does not mean safe.</p>
	</Card>

	<div class="stack">
		<Card id="apps" title="Apps" subpage>
			{#if !apps}
				<p class="note">{failed ? '◌ Status unknown: could not load. Use Refresh to try again.' : 'Loading…'}</p>
			{:else}
				<ResponsiveTable
					caption="Apps and their dependencies"
					hideCaption
					cardsWhenTight
					columns={[
						{ key: 'app', label: 'App' },
						{ key: 'state', label: 'State', phone: 'state' },
						{ key: 'found', label: 'Problems', phone: 'row' },
						{ key: 'act', label: 'Actions', phone: 'actions' }
					]}
					rows={apps}
					rowKey={(a) => a.service}
					rowLabel={(a) => a.service}
					empty="There are no apps yet."
				>
					{#snippet phone(a)}
						{const off = $derived(!a.on && a.state !== 'unavailable')}
						{const found = $derived(a.on && a.state === 'ok' ? depProblems(a) : '')}
						<Line
							about="for {a.service}"
							facts={off ? ['Not checked', !admin && 'an administrator can switch it on'] : a.state === 'unavailable' ? [a.reason] : [a.file && `${a.file}${a.whole_repo ? ', which covers the whole repository' : ''}`, a.state === 'ok' && a.asked_at ? `checked ${absolute(a.asked_at)}` : a.reason]}
							menu={[
								...(a.on && a.state !== 'waiting' && a.state !== 'unavailable' ? [{ label: 'Check now', disabled: busy, onpick: () => checkNow(a, document.activeElement as HTMLButtonElement) }] : []),
								...(admin && a.on ? [{ label: 'Turn off', disabled: busy, onpick: () => turnOff(a, document.activeElement as HTMLButtonElement) }] : [])
							]}
						>
							{#snippet name()}{#if a.counts?.total}<button type="button" onclick={() => show(a)}>{a.service}<span class="sr">: details</span></button>{:else}{a.service}{/if}{/snippet}
							{#snippet badge()}
								{#if a.state === 'unavailable'}<Badge symbol="○" word={DEP_WORDS[a.state]} tone="dashed" />
								{:else if off}<Badge symbol="○" word="Off" tone="dashed" />
								{:else if a.state === 'ok' && a.counts?.total}<Badge icon="warn" word="{a.counts.total} {a.counts.total === 1 ? 'problem' : 'problems'}" />
								{:else if a.state === 'ok'}<Badge icon="ok" word={found || DEP_WORDS[a.state]} />
								{:else}<Badge symbol="?" word={DEP_WORDS[a.state]} tone="dashed" />{/if}
							{/snippet}
							{#snippet action()}{#if admin && a.state !== 'unavailable' && (!a.on || a.state === 'waiting')}<button type="button" class="line-button" aria-disabled={busy} onclick={(e) => turnOn(a, e.currentTarget)}>Turn on<span class="sr"> for {a.service}</span></button>{/if}{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(a, key)}
						{#if key === 'app'}<span><b>{a.service}</b>{#if a.file}{' '}<span class="small">{a.file}{a.whole_repo ? ', which covers the whole repository' : ''}</span>{/if}</span>
						{:else if key === 'state'}
							<span>
								{#if a.state === 'ok'}<Badge icon="ok" word={DEP_WORDS[a.state]} />
								{:else if a.state === 'off' || a.state === 'unavailable'}<Badge symbol="○" word={DEP_WORDS[a.state]} tone="dashed" />
								{:else}<Badge symbol="?" word={DEP_WORDS[a.state]} tone="dashed" />{/if}
								{#if a.reason}{' '}<span class="small">{a.reason}</span>{/if}
								{#if a.state === 'ok' && a.asked_at}{' '}<span class="small">Asked {absolute(a.asked_at)}</span>{/if}
							</span>
						{:else if key === 'found'}{a.on ? depProblems(a) : 'Unknown'}
						{:else if a.state === 'unavailable'}
							{#if admin && a.on}<button type="button" aria-disabled={busy} onclick={(e) => turnOff(a, e.currentTarget)}>Turn off<span class="sr"> for {a.service}</span></button>{:else}<span class="small">–</span>{/if}
						{:else}
							<span class="btns">
								{#if a.counts?.total}<button type="button" onclick={() => show(a)}>Details<span class="sr"> of {a.service}</span></button>{/if}
								{#if a.on && a.state !== 'waiting'}<button type="button" aria-disabled={busy} onclick={(e) => checkNow(a, e.currentTarget)}>Check now<span class="sr">: {a.service}</span></button>{/if}
								{#if admin && (!a.on || a.state === 'waiting')}<button type="button" aria-disabled={busy} onclick={(e) => turnOn(a, e.currentTarget)}>Turn on<span class="sr"> for {a.service}</span></button>{/if}
								{#if admin && a.on}<button type="button" aria-disabled={busy} onclick={(e) => turnOff(a, e.currentTarget)}>Turn off<span class="sr"> for {a.service}</span></button>{/if}
								{#if !admin && !a.on}<span class="small">An administrator can switch it on</span>{/if}
							</span>
						{/if}
					{/snippet}
				</ResponsiveTable>
			{/if}
		</Card>
	</div>
</GuardShell>

<Dialog bind:this={detail} title={open ? `Problems in ${open.app.service}` : ''} headingFirst wide onclose={() => (open = undefined)}>
	{#if open}
		{#if open.app.state !== 'ok'}<p class="unknown-note">{open.app.reason ?? 'These results may not be complete.'}</p>{/if}
		<p>To fix: update the package in your project, commit the new lock file and deploy.</p>
		<ul class="found" role="list">
			{#each open.items as f (`${f.id} ${f.ecosystem} ${f.package} ${f.version}`)}
				<li>
					<p><code>{f.package}</code> <code>{f.version}</code> <Badge symbol={f.harmful || f.used ? '!' : '·'} word={f.harmful ? 'Known to be harmful' : f.used ? 'Used in attacks' : severity(f.severity)} />{#if f.dev}{' '}<span class="small">Only for development</span>{/if}</p>
					{#if f.harmful}<p><b>Remove this package now. Then change the passwords and keys this app can read.</b></p>{/if}
					{#if f.summary}<p>OSV says: {f.summary}</p>{/if}
					<p class="small">{f.fixed?.length ? `Fixed in ${f.fixed.join(' or ')}` : 'No fixed version listed'} · {severity(f.severity)} · <a href={f.link} rel="noreferrer noopener" target="_blank">{f.id}<span class="sr"> (opens osv.dev)</span></a></p>
				</li>
			{/each}
		</ul>
		{#if open.more}<p class="note">{open.more} more are not listed.</p>{/if}
		<p class="small">“Copy for your AI” copies package names, versions, ids and fixed versions only.</p>
		<p role="status">{copied}</p>
		<div class="actions end">
			<button type="button" onclick={() => detail?.close()}>Close</button>
			<button type="button" class="primary" onclick={copy}>Copy for your AI</button>
		</div>
	{/if}
</Dialog>

<style>
	.btns {
		display: inline-flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.found {
		margin: 0 0 1rem;
		padding: 0;
		list-style: none;
	}
	.found li {
		padding: 0.75rem 0;
		border-bottom: 1px solid var(--line);
	}
	.found p {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.end {
		justify-content: flex-end;
	}
</style>
