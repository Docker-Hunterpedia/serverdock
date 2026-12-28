<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import OtpInput from '../../../../../lib/OtpInput.svelte';
	import PageHeading from '../../../../../lib/PageHeading.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { openMenu } from '../../../../../lib/preview/project/pop.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import { deploy, say, services, shop, type Variable } from '../../../../../lib/preview/project/state.svelte';

	type Scope = 'project' | 'environment';
	let revealed = $state(false);
	let code = $state('');
	let codeError = $state('');
	let after: (() => void) | undefined;
	let codeDialog: Dialog | undefined = $state();
	let editDialog: Dialog | undefined = $state();
	let envDialog: Dialog | undefined = $state();
	let scope: Scope = $state('environment');
	let editing = $state('');
	let name = $state('');
	let value = $state('');
	let error = $state('');
	let text = $state('');

	const listOf = (s: Scope) => (s === 'project' ? shop.projectVars : shop.envVars);
	const set = (s: Scope, v: Variable[]) => (s === 'project' ? (shop.projectVars = v) : (shop.envVars = v));
	const ref = (s: Scope, n: string) => `\${{${s}.${n}}}`;
	const stale = $derived(shop.stale.filter((n) => services().some((s) => s.name === n)));
	const deploying = $derived(services().some((s) => stale.includes(s.name) && s.state === 'deploying'));
	const changed = (users: string[]) => (shop.stale = [...new Set([...shop.stale, ...users])]);

	/** Values are shown only after a code. */
	function withCode(then: () => void) {
		if (revealed) return then();
		code = codeError = '';
		after = then;
		codeDialog?.open();
	}
	function confirmCode(e: SubmitEvent) {
		e.preventDefault();
		if (code.length !== 6) return void (codeError = 'Enter the 6 digits from your authenticator app.');
		revealed = true;
		codeDialog?.close();
		after?.();
	}
	function edit(s: Scope, v?: Variable) {
		scope = s;
		editing = v?.name ?? '';
		name = v?.name ?? '';
		value = '';
		error = '';
		editDialog?.open();
	}
	function save(e: SubmitEvent) {
		e.preventDefault();
		const n = name.trim();
		if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(n)) return void (error = 'Use letters, digits and underscores, not starting with a digit.');
		if (n !== editing && listOf(scope).some((v) => v.name === n)) return void (error = `${n} is already there.`);
		const old = listOf(scope).find((v) => v.name === editing);
		const next: Variable = { name: n, value: value || old?.value || '', usedBy: old?.usedBy ?? [] };
		set(scope, old ? listOf(scope).map((v) => (v === old ? next : v)) : [...listOf(scope), next]);
		changed(next.usedBy);
		editDialog?.close();
		say(`${n} saved.`);
	}
	function asEnv(s: Scope) {
		withCode(() => {
			scope = s;
			text = listOf(s).map((v) => `${v.name}=${v.value}`).join('\n');
			error = '';
			envDialog?.open();
		});
	}
	function saveEnv(e: SubmitEvent) {
		e.preventDefault();
		const next: Variable[] = [];
		const users: string[] = [];
		for (const [i, line] of text.split('\n').entries()) {
			if (!line.trim() || line.startsWith('#')) continue;
			const m = /^([A-Za-z_][A-Za-z0-9_]*)=(.*)$/.exec(line);
			if (!m) return void (error = `Line ${i + 1} is not NAME=value. Nothing was saved.`);
			const old = listOf(scope).find((v) => v.name === m[1]);
			next.push({ name: m[1], value: m[2], usedBy: old?.usedBy ?? [] });
			if (old && old.value !== m[2]) users.push(...old.usedBy);
		}
		for (const v of listOf(scope)) if (!next.some((n) => n.name === v.name)) users.push(...v.usedBy);
		set(scope, next);
		changed(users);
		envDialog?.close();
		say('Variables saved.');
	}
	const rowMenu = (s: Scope, v: Variable, button: HTMLElement) =>
		openMenu(
			`Actions for ${v.name}`,
			[
				{ label: 'Change value', icon: 'edit', onpick: () => edit(s, v) },
				{ label: 'Copy reference', icon: 'copy', onpick: () => { void navigator.clipboard?.writeText(ref(s, v.name)).catch(() => {}); say(`Copied ${ref(s, v.name)}.`); } },
				'separator',
				{ label: 'Delete', icon: 'trash', danger: true, onpick: () => { set(s, listOf(s).filter((x) => x.name !== v.name)); changed(v.usedBy); say(`${v.name} deleted.`); } }
			],
			button
		);
	const columns = [
		{ key: 'name', label: 'Name' },
		{ key: 'value', label: 'Value' },
		{ key: 'used', label: 'Used by' },
		{ key: 'more', label: 'Actions' }
	];
</script>

<svelte:head><title>Variables · {shop.name} · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Variables</PageHeading>
		<p class="sub">Values that several services share.</p>
	</div>
	<div class="actions">
		<button type="button" class="primary" onclick={() => edit('environment')}><PIcon name="plus" /> Add variable</button>
		<button type="button" onclick={() => (revealed ? (revealed = false) : withCode(() => {}))}>{revealed ? 'Hide values' : 'Reveal values'}</button>
	</div>
</div>

<div class="apply" class:ok={!stale.length}>
	{#if stale.length}
		<p><StatusIcon name="warn" /> <span><b>{stale.join(' and ')} {stale.length === 1 ? 'runs' : 'run'} with older values.</b> A service gets changes when it is deployed.</span></p>
		<button type="button" aria-disabled={deploying ? 'true' : undefined} onclick={() => !deploying && stale.forEach(deploy)}>{deploying ? 'Deploying…' : `Deploy ${stale.length} ${stale.length === 1 ? 'service' : 'services'}`}</button>
	{:else}
		<p><StatusIcon name="ok" /> <span>All services run with the current values. After a change, a service needs a deploy.</span></p>
	{/if}
</div>

{#snippet section(s: Scope, title: string, explain: string)}
	<div class="stack">
		<Card id="vars-{s}" {title}>
			{#snippet actions()}<button type="button" onclick={() => asEnv(s)}>Edit as .env</button>{/snippet}
			<p class="note">{explain} Write <code>{ref(s, 'NAME')}</code> in a service's variable to use one.</p>
			<ResponsiveTable caption={title} hideCaption colClasses={['v-name', 'v-value', 'v-used', 'v-more']} {columns} rows={listOf(s)} rowKey={(v) => v.name} rowLabel={(v) => v.name} empty="No variables yet.">
				{#snippet cell(v: Variable, key: string)}
					{#if key === 'name'}<code>{v.name}</code>
					{:else if key === 'value'}{#if revealed}<code class="brk">{v.value}</code>{:else}<span aria-hidden="true" class="hidden">••••••••</span><span class="sr">Hidden</span>{/if}
					{:else if key === 'used'}{v.usedBy.join(', ') || 'No service'}
					{:else}<button type="button" class="dots" aria-haspopup="menu" onclick={(e) => rowMenu(s, v, e.currentTarget)}><PIcon name="more" /><span class="sr">Actions for {v.name}</span></button>{/if}
				{/snippet}
			</ResponsiveTable>
		</Card>
	</div>
{/snippet}

{@render section('project', 'Project variables', 'The same in every environment.')}
{@render section('environment', `Environment variables: ${shop.env}`, `Only for ${shop.env}.`)}

<Dialog bind:this={codeDialog} title="Show the values of {shop.name}?" headingFirst>
	<form onsubmit={confirmCode} novalidate>
		<p>The values are shown on this page until you hide them or leave.</p>
		<OtpInput id="var-code" label="6-digit code" bind:value={code} invalid={!!codeError} describedby="var-code-msg" />
		<p id="var-code-msg" class={codeError ? 'error' : 'hint'}>{codeError || 'From your authenticator app. In this preview any 6 digits work.'}</p>
		<div class="actions"><button type="button" onclick={() => codeDialog?.close()}>Cancel</button><button type="submit" class="primary">Show values</button></div>
	</form>
</Dialog>

<Dialog bind:this={editDialog} title={editing ? `Change ${editing}` : 'Add variable'}>
	<form onsubmit={save} novalidate>
		{#if !editing}
			<div class="field"><label for="v-scope">Where</label><select id="v-scope" bind:value={scope}><option value="environment">This environment: {shop.env}</option><option value="project">The whole project</option></select></div>
		{/if}
		<Field id="v-name" label="Name" bind:value={name} {error} readonly={!!editing} />
		<Field id="v-value" label="Value" type="password" bind:value noManager hint={editing ? 'Leave empty to keep the value.' : 'Kept encrypted and hidden.'} />
		<div class="actions"><button type="button" onclick={() => editDialog?.close()}>Cancel</button><button type="submit" class="primary">Save variable</button></div>
	</form>
</Dialog>

<Dialog bind:this={envDialog} title="Edit {scope} variables" wide>
	<form onsubmit={saveEnv} novalidate>
		<div class="field">
			<label for="v-env">One NAME=value per line</label>
			<textarea id="v-env" rows="10" spellcheck="false" bind:value={text} aria-invalid={error ? 'true' : undefined}></textarea>
			{#if error}<p class="error">{error}</p>{/if}
		</div>
		<div class="actions"><button type="button" onclick={() => envDialog?.close()}>Cancel</button><button type="submit" class="primary">Save variables</button></div>
	</form>
</Dialog>

<style>
	.head .primary {
		gap: 0.375rem;
	}
	.apply {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem 1.5rem;
		margin-bottom: 1.125rem;
		padding: 0.75rem 1rem;
		border: 1px solid var(--amber);
		border-radius: 0.625rem;
		background: var(--surface-soft);
	}
	.apply.ok {
		border-color: var(--line-2);
	}
	.apply p {
		display: flex;
		gap: 0.625rem;
		margin: 0;
		flex: 1 1 18rem;
	}
	.apply p :global(.status-icon) {
		margin-top: 0.1875rem;
	}
	:global(col.v-name) {
		width: 28%;
	}
	:global(col.v-value) {
		width: 42%;
	}
	:global(col.v-used) {
		width: 20%;
	}
	:global(col.v-more) {
		width: 10%;
	}
	.hidden {
		color: var(--faint);
		letter-spacing: 0.1em;
	}
	.dots {
		display: inline-grid;
		place-items: center;
		width: var(--target);
		padding: 0;
	}
	textarea {
		font-family: var(--mono);
	}
	.actions {
		justify-content: flex-end;
	}
	.head .actions {
		justify-content: flex-start;
	}
	code {
		white-space: nowrap;
	}
	code.brk {
		white-space: normal;
	}
</style>
