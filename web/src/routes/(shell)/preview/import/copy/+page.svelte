<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import { GROUPS, gb, plural, type App } from '../../../../../lib/preview/import/data';
	import Head from '../../../../../lib/preview/import/Head.svelte';
	import Note from '../../../../../lib/preview/import/Note.svelte';
	import { allCopied, appsOf, chosenApps, chosenGroups, copied, move, product, retry, save, startCopy } from '../../../../../lib/preview/import/move.svelte';

	const STAGES = ['Create', 'Copy data', 'Start', 'Check'];
	const apps = $derived(chosenGroups().flatMap((g) => appsOf(g.id)));
	const ready = $derived(apps.filter(copied).length);
	const failed = $derived(apps.filter((a) => move.copy[a.id]?.failed));
	const started = $derived(apps.some((a) => move.copy[a.id]));
	// The copy goes on after leaving the page; after a reload it starts again where it was.
	$effect(() => {
		if (!move.copying && started && !allCopied() && !failed.length) startCopy();
	});

	const stage = (a: App, i: number) => {
		const c = move.copy[a.id];
		if (!a.running && i > 1) return 'Not needed';
		if (!c) return 'Waiting';
		if (i < c.step) return 'Done';
		if (i > c.step) return 'Waiting';
		if (c.failed) return 'Failed';
		return move.copying && apps.find((x) => !copied(x) && !move.copy[x.id]?.failed)?.id === a.id ? 'Now' : 'Waiting';
	};

	const dataOf = (a: App) => ({ 'shop/web': 2.1, 'shop/api': 0, 'shop/worker': 0, blog: 3, 'tools/files': 4.6, 'status/page': 0.3, 'crm/app': 0.5 })[a.id] ?? 0;
	const testLink = (a: App) => `https://203.0.113.10:${9001 + apps.filter((x) => x.domains.length).findIndex((x) => x.id === a.id)}`;
	const checks = (a: App) =>
		({
			'shop/web': ['The shop opens and shows its products', 'Uploaded pictures show', 'Signing in works'],
			'shop/api': ['It answers on its health address', 'An order you know is there'],
			blog: ['Posts and pictures show', 'Signing in to the editor works'],
			'docs/site': ['It asks for the password', 'Pages open'],
			'tools/files': ['A file under /files opens', 'Signing in works'],
			'status/page': ['The monitors are listed', 'History shows'],
			'crm/app': ['Signing in works', 'A customer you know is there']
		})[a.id] ?? ['It opens and shows its data'];

	const log = (a: App) => {
		const c = move.copy[a.id];
		if (!c) return 'Waiting to start.';
		const lines = [`create  ${a.id}: made in ServerDock, schedules off`];
		if (c.step >= 2 || (c.step >= 1 && !a.running)) lines.push(`data    ${dataOf(a) ? `${gb(dataOf(a))} copied from a copy of the volume` : 'no data to copy'}`);
		if (a.id.startsWith('shop/') && c.step >= 2) lines.push('data    database db: dumped (6.4 GB) and restored');
		if (a.id === 'crm/app' && c.step >= 2) lines.push('data    database db: old one stopped, volume copied (1.1 GB), old one started again');
		if (c.step >= 3) lines.push(a.id === 'crm/app' ? 'start   containers are running, database is mariadb:11 as before' : 'start   containers are running');
		if (c.failed) lines.push('check   GET /files/ answered 404, expected 200');
		else if (c.step >= 4) lines.push(a.running ? 'check   answered 200' : 'start   left stopped, as it was');
		return lines.join('\n');
	};

	let vars: Dialog | undefined = $state();
	let smtp = $state('smtp.example.com');
	let payment = $state('');
	function saveVars(e: SubmitEvent) {
		e.preventDefault();
		move.testVars = true;
		save();
		vars?.close();
	}
</script>

<svelte:head><title>Copy and test · ServerDock</title></svelte:head>

<Head step={3} title="Copy and test" sub={move.chosen['crm/app'] ? 'Copies start beside the old apps. Old apps keep serving your visitors; crm pauses for about a minute.' : 'Copies start beside the old apps. Old apps keep serving your visitors.'}>
	{#snippet actions()}
		{#if !started}<button type="button" class="primary" onclick={startCopy}>Start copying</button>
		{:else if allCopied()}<a class="primary" href="/preview/import/switch">Continue to switch</a>{/if}
	{/snippet}
</Head>

<Note tone="warn" title="Test copies use your real variables">
	<p>Schedules stay off, but an app itself could send real e-mails or take real payments.{move.testVars ? ' The test copies use your changed variables.' : ''}</p>
	<div class="actions"><button type="button" onclick={() => vars?.open()}>Change variables for the test</button></div>
</Note>

<p class="sum" role="status">
	{#if !started}{plural(apps.length, 'app')} to copy. Nothing has started.
	{:else}{ready} of {plural(apps.length, 'app')} ready{failed.length ? `, ${failed.length} failed` : ''}.{/if}
</p>

{#each chosenGroups() as g (g.id)}
	{@const info = GROUPS.find((x) => x.id === g.id)}
	{#each appsOf(g.id) as a (a.id)}
		{@const c = move.copy[a.id]}
		<section class="app" class:bad={c?.failed} aria-label={a.label}>
			<div class="ah">
				<h2>{a.label}</h2>
				{#if info && appsOf(g.id).length > 1}<span class="small">Switches with {info.name}</span>{/if}
				<span class="st">
					{#if c?.failed}<StatusIcon name="error" /> Failed
					{:else if copied(a)}<StatusIcon name="ok" /> {a.running ? 'Ready to test' : 'Copied, stays stopped'}
					{:else if c}<span class="spin" aria-hidden="true"></span> Copying
					{:else}Waiting{/if}
				</span>
			</div>
			<ol role="list">
				{#each STAGES as s, i (s)}
					{@const word = stage(a, i)}
					<li class:done={word === 'Done'} class:fail={word === 'Failed'} class:now={word === 'Now'}>
						<b>{s}{#if i === 1 && dataOf(a)}, {gb(dataOf(a))}{/if}</b>
						<span>{word}</span>
					</li>
				{/each}
			</ol>
			{#if a.id === 'crm/app' && !copied(a)}
				<p class="pause"><StatusIcon name="warn" /> <span>The old MariaDB is stopped while its volume is copied, so crm.example.com may not work for about a minute.</span></p>
			{/if}
			{#if c?.failed}
				<div class="problem">
					<p><b>The check failed: /files/ answers 404.</b> The “strip-prefix” rule did not move, so the app gets an address it does not know. The old app is not affected.</p>
					<p class="small">Set the app’s base address to /files in its variables, or keep this app in {product()}.</p>
					<button type="button" onclick={() => retry(a.id)}><PIcon name="restart" /> Try again</button>
				</div>
			{/if}
			{#if copied(a) && a.running}
				<div class="test">
					{#if a.domains.length}
						<p class="link-row"><a class="button" href={testLink(a)} target="_blank" rel="noreferrer"><PIcon name="external" /> Open test link<span class="sr"> for {a.label} (opens in a new tab)</span></a><code>{testLink(a)}</code></p>
					{:else}<p class="small">It has no domain, so there is no test link. Read its log below.</p>{/if}
					<fieldset>
						<legend>Check before you switch</legend>
						{#each a.domains.length ? checks(a) : ['Its log shows no errors'] as text (text)}
							<label class="chk"><input type="checkbox" bind:checked={() => !!move.checked[`${a.id}:${text}`], (v) => { move.checked[`${a.id}:${text}`] = v; save(); }} /> {text}</label>
						{/each}
					</fieldset>
				</div>
			{/if}
			<details>
				<summary>Log<span class="sr"> of {a.label}</span></summary>
				<pre class="codeblock"><code>{log(a)}</code></pre>
			</details>
		</section>
	{/each}
{/each}

{#if apps.some((a) => a.domains.length)}
	<p class="foot">A test link is private: it opens only for you while you are signed in. Your browser may warn about its certificate, because real certificates come with the switch.</p>
{/if}

<Dialog bind:this={vars} title="Variables for the test copies">
	<form onsubmit={saveVars}>
		<p>Only the test copies use these. When you switch an app it gets your real values back.</p>
		<Field id="t-smtp" label="SMTP_HOST for shop/api" bind:value={smtp} hint="Point it at a mail server that delivers nothing, such as a test inbox." />
		<Field id="t-pay" label="PAYMENT_KEY for shop/api" type="password" noManager bind:value={payment} hint="The test key of your payment provider. Leave empty to keep the real one." />
		<div class="actions">
			<button type="button" onclick={() => vars?.close()}>Cancel</button>
			<button type="submit" class="primary">Save for the test</button>
		</div>
	</form>
</Dialog>

<style>
	.sum {
		margin: 0 0 0.875rem;
		font-weight: 600;
	}
	.app {
		margin: 0 0 0.75rem;
		padding: 0.875rem 1.25rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.app.bad {
		border-color: var(--red);
	}
	.ah {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.875rem;
		margin-bottom: 0.625rem;
	}
	h2 {
		margin: 0;
		font-size: 0.9375rem;
		overflow-wrap: anywhere;
	}
	.ah .small {
		display: inline;
	}
	.st {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		margin-left: auto;
		font-weight: 550;
	}
	.spin {
		width: 0.875rem;
		height: 0.875rem;
		border: 1.5px solid var(--info);
		border-right-color: transparent;
		border-radius: 50%;
		animation: turn 0.9s linear infinite;
	}
	@keyframes turn {
		to {
			transform: rotate(1turn);
		}
	}
	ol {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 0.375rem;
		margin: 0;
		padding: 0;
		list-style: none;
		font-size: 0.8125rem;
	}
	ol li {
		padding-top: 0.375rem;
		border-top: 3px solid var(--line-2);
	}
	ol li.done {
		border-top-color: var(--accent-mark);
	}
	ol li.now {
		border-top-color: var(--info);
	}
	ol li.fail {
		border-top-color: var(--red);
	}
	ol b {
		display: block;
		font-weight: 600;
	}
	ol span {
		color: var(--faint);
	}
	@media (max-width: 30rem) {
		ol {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}
	.pause {
		display: flex;
		gap: 0.5rem;
		margin: 0.625rem 0 0;
	}
	.problem {
		margin-top: 0.875rem;
	}
	.problem p {
		margin: 0 0 0.5rem;
	}
	.problem button,
	.link-row a {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
	}
	.test {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem 2rem;
		margin-top: 0.875rem;
	}
	.test > * {
		flex: 1 1 18rem;
		margin: 0;
	}
	.link-row {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 0.375rem;
	}
	fieldset {
		padding: 0;
		border: 0;
		min-width: 0;
	}
	legend {
		padding: 0;
		font-weight: 600;
		margin-bottom: 0.25rem;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: 1.875rem;
	}
	.chk input {
		width: 1rem;
		height: 1rem;
		flex: none;
		margin: 0;
		accent-color: var(--accent);
	}
	@media (max-width: 56.24rem) {
		.chk {
			min-height: var(--target);
		}
	}
	details {
		margin-top: 0.625rem;
	}
	summary {
		width: fit-content;
		color: var(--muted);
		font-weight: 500;
		padding: 0.25rem 0;
	}
	pre {
		margin: 0.375rem 0 0;
		white-space: pre-wrap;
	}
	.foot {
		margin: 1rem 0 0;
		color: var(--faint);
		font-size: 0.8125rem;
	}
</style>
