<script lang="ts">
	import Badge from '../../../../lib/Badge.svelte';
	import Line from '../../../../lib/Line.svelte';
	// ShieldDock > App protection (plan 0040, G): every protected app as its server confirmed it,
	// Under attack, the rules for all apps and the settings of the request logs.
	import { onDestroy, onMount } from 'svelte';
	import { ApiError, runAction } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import Card from '../../../../lib/Card.svelte';
	import GuardAttack from '../../../../lib/GuardAttack.svelte';
	import GuardRules from '../../../../lib/GuardRules.svelte';
	import GuardStart from '../../../../lib/GuardStart.svelte';
	import GuardShell from '../../../../lib/GuardShell.svelte';
	import GuardStatus from '../../../../lib/GuardStatus.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import { consoleOff, RESTART_SENTENCE, focusStatus, getGuard, guardChange, stateMark, type Guard } from '../../../../lib/guard';
	import { absolute } from '../../../../lib/time';

	type S = components['schemas'];
	type Overview = S['GuardOverviewOutput'];
	type App = Overview['apps'][number];
	type Person = S['MembersListOutput']['people'][number];

	let shell: GuardShell | undefined = $state();
	let overview: Overview | undefined = $state();
	let rules: Guard | undefined = $state();
	let starter: GuardStart | undefined = $state();
	let services: string[] = $state([]);
	/** Apps that a visitor can reach: only these need protection. */
	let open: { service: string; server: string }[] = $state([]);
	let people: Person[] = $state([]);
	let failed = $state(false);
	let chosen = $state('');
	let logMB = $state('');
	let members = $state(false);
	let busy = $state(false);
	let sizeError = $state('');
	let ctrl: AbortController | undefined;

	async function load(announce = false): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const [o, r, s, p] = await Promise.all([
				runAction<Overview>('guard.overview', {}, c.signal),
				getGuard('', c.signal),
				runAction<S['ServicesListOutput']>('services.list', {}, c.signal),
				runAction<S['MembersListOutput']>('members.list', {}, c.signal)
			]);
			if (c !== ctrl) return false;
			// what was typed into the log settings and not saved stays
			if (!overview || logMB === String(overview.log_mb)) logMB = String(o.log_mb);
			if (!overview || members === overview.member_addresses) members = o.member_addresses;
			overview = o;
			rules = r;
			services = s.services.map((x) => x.service);
			open = s.services.filter((x) => x.domains?.length || x.public_port).map((x) => ({ service: x.service, server: x.server ?? '' }));
			people = p.people;
			chosen ||= o.apps[0]?.service ?? services[0] ?? '';
			failed = false;
			if (announce) await shell?.say('Updated.');
			return true;
		} catch (e) {
			if (c !== ctrl) return false;
			failed = true;
			await shell?.fail(e, 'Could not load the app protection.');
			return false;
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl?.abort());

	async function saved(message: string) {
		if (await load()) await shell?.say(message);
		else if (message) await shell?.say(`${message} The page could not be loaded again: use Refresh.`);
	}

	async function saveLogs(e: Event) {
		e.preventDefault();
		if (busy) return;
		sizeError = !/^\d+$/.test(logMB) || Number(logMB) < 50 || Number(logMB) > 2000 ? 'The log size is 50 to 2000 MB.' : '';
		if (sizeError) return shell!.alert(sizeError, [{ id: 'log-mb', text: 'Size on each server' }]);
		busy = true;
		try {
			const out = await guardChange<{ notice?: string }>('guard.settings_set', { version: overview!.rules_version, log_mb: Number(logMB), member_addresses: members });
			await saved(`Saved the request log settings.${out.notice ? ` ${out.notice}` : ''}`);
			await focusStatus();
		} catch (err) {
			await load();
			if (err instanceof ApiError && err.code === 'guard_changed') await shell?.alert('The settings were changed meanwhile. Nothing was saved. Your input is kept: check it and save again.');
			else await shell?.fail(err, 'Nothing was saved.', 'the fields show what is saved');
		} finally {
			busy = false;
		}
	}

	type Row = { service: string; server: string; app?: App };
	const rows = $derived.by((): Row[] => {
		const apps = overview?.apps ?? [];
		const rest = open.filter((o) => !apps.some((a) => a.service === o.service));
		return [...apps.map((a) => ({ service: a.service, server: a.server ?? '', app: a })), ...rest];
	});
	const isOn = (r: Row) => !!r.app && r.app.status.state !== 'off';
	const hrefOf = (service: string) => `/services/${service.split('/').map(encodeURIComponent).join('/')}/protection`;
	const appOf = (service: string) => overview?.apps.find((a) => a.service === service);
	const who = $derived(people.filter((p) => p.role === 'member'));
	const tokens = $derived(people.reduce((n, p) => n + p.tokens, 0));
	const columns = [
		{ key: 'app', label: 'App' },
		{ key: 'server', label: 'Server', phone: 'detail' },
		{ key: 'state', label: 'Protection', phone: 'row' },
		{ key: 'attack', label: 'Under attack', phone: 'row' },
		{ key: 'do', label: 'Action', phone: 'actions' }
	];
</script>

<svelte:head><title>App protection · ShieldDock · ServerDock</title></svelte:head>

<GuardShell bind:this={shell} title="App protection" sub="Refuses scanners, floods of requests and unwanted addresses before they reach an app." onrefresh={() => load(true)}>
	{#if !overview || !rules}
		<p class="note">{failed ? '◌ Status unknown: could not load. Use Refresh to try again.' : 'Loading…'}</p>
	{:else}
		<ol class="steps" aria-label="How it works">
			<li><b>Turn it on for an app</b><span>One button below. You see what it switches on before it is saved.</span></li>
			<li><b>It watches for 24 hours</b><span>Scanners and bans are only counted, so you can check that no real visitor is caught.</span></li>
			<li><b>Then it refuses them</b><span>Open the app's settings at any time for limits, rules and the browser check.</span></li>
		</ol>
		<div class="stack">
			{#if failed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load again. What is shown may be out of date.</p>{/if}
			<Card id="apps" title="Your apps" testid="protected-apps">
				<ResponsiveTable caption="Your apps" hideCaption {columns} {rows} rowKey={(r: Row) => r.service} rowLabel={(r: Row) => r.service} empty="No app has a domain or a public port yet, so there is nothing to protect.">
					{#snippet phone(r: Row)}
						{const st = $derived(r.app?.status ?? { state: 'off', reason: undefined })}
						{const server = $derived(new Set(rows.map((x) => x.server || 'local')).size > 1 && (r.server && r.server !== 'local' ? r.server : 'This server'))}
						<Line facts={[server, st.reason, r.app?.attack_until && `under attack until ${absolute(r.app.attack_until)}`]}>
							{#snippet name()}<a href={hrefOf(r.service)}>{r.service}</a>{/snippet}
							{#snippet badge()}
								<span data-state={st.state}>{#if r.app?.attack_until}<Badge icon="error" word="Under attack" tone="strong" />{:else if st.state === 'off'}<Badge symbol="○" word={stateMark(st.state).word} tone="dashed" />{:else if st.state === 'enforcing'}<Badge icon="ok" word={stateMark(st.state).word} />{:else}<Badge symbol={stateMark(st.state).symbol} word={stateMark(st.state).word} />{/if}</span>
							{/snippet}
							{#snippet action()}
								{#if !isOn(r)}
									{#if r.app && consoleOff(r.app.status)}<a class="button line-button" href={hrefOf(r.service)}>Switch on again<span class="sr"> for {r.service}</span></a>
									{:else}<button type="button" class="line-button" onclick={() => starter?.open(r.service)}>Turn on<span class="sr"> protection for {r.service}</span></button>{/if}
								{/if}
							{/snippet}
						</Line>
					{/snippet}
					{#snippet cell(r: Row, key: string)}
						{#if key === 'app'}<a class="long" href={hrefOf(r.service)}>{r.service}</a>
						{:else if key === 'server'}{r.server && r.server !== 'local' ? r.server : 'This server'}
						{:else if key === 'state'}
							{const st = $derived(r.app?.status ?? { state: 'off', reason: undefined })}
							<span class="long" data-state={st.state}><span aria-hidden="true" class={{ 'icon-ok': st.state === 'enforcing' }}>{stateMark(st.state).symbol}</span> {stateMark(st.state).word}{st.reason ? `: ${st.reason}` : ''}</span>
						{:else if key === 'attack'}{r.app?.attack_until ? `Until ${absolute(r.app.attack_until)}` : 'Off'}
						{:else if isOn(r)}<a class="button" href={hrefOf(r.service)}>Settings<span class="sr"> of the protection of {r.service}</span></a>
						{:else if r.app && consoleOff(r.app.status)}<a class="button" href={hrefOf(r.service)}>Switch on again<span class="sr"> for {r.service}</span></a>
						{:else}<button type="button" class="primary" onclick={() => starter?.open(r.service)}>Turn on<span class="sr"> protection for {r.service}</span></button>{/if}
					{/snippet}
				</ResponsiveTable>
				<p class="small">{RESTART_SENTENCE}</p>
			</Card>

			<div class="duo">
			<Card id="attack" title="An app is under attack now">
				<p>One button for the strictest protection. It ends by itself after the hours you choose.</p>
				{#if !services.length}<p>There is no app yet.</p>
				{:else}
					<div class="field">
						<label for="attack-app">App</label>
						<select id="attack-app" bind:value={chosen}>{#each services as s (s)}<option value={s}>{s}</option>{/each}</select>
					</div>
					<GuardAttack service={chosen} until={appOf(chosen)?.attack_until} off={!!appOf(chosen) && consoleOff(appOf(chosen)!.status)} canEdit onsaved={saved} onfail={(m) => void shell?.alert(m)} />
					<p class="acts"><a class="button" href={hrefOf(chosen)}>Open its protection settings</a></p>
				{/if}
			</Card>
			<Card id="logs" title="Request logs">
				<form onsubmit={saveLogs} novalidate>
					<div class="field">
						<label for="log-mb">Size on each server, in MB</label>
						<input id="log-mb" inputmode="numeric" bind:value={logMB} aria-describedby={sizeError ? 'log-mb-hint log-mb-error' : 'log-mb-hint'} aria-invalid={sizeError ? 'true' : undefined} />
						<p id="log-mb-hint" class="hint">50 to 2000. The oldest lines go first.</p>
						{#if sizeError}<p id="log-mb-error" class="error">{sizeError}</p>{/if}
					</div>
					<label class="chk"><input type="checkbox" bind:checked={members} aria-describedby="members-who" /> Members and API tokens see visitor addresses</label>
					<p id="members-who" class="small">
						Visitor addresses are personal data. Who would see them: {who.length ? who.map((p) => p.username).join(', ') : 'no member at present'}, anyone you invite as a member later, and {tokens} API {tokens === 1 ? 'token' : 'tokens'} that exist now.
					</p>
					<p class="actions"><button type="submit" aria-disabled={busy ? 'true' : undefined}>Save log settings</button></p>
				</form>
			</Card>
			</div>

			<Card id="all-rules" title="Rules for all apps" testid="all-rules">
				<GuardStatus status={overview.rules_status} testid="rules-state" />
				{#if overview.servers_behind.length}<p class="unknown-note" data-testid="servers-behind">These servers do not have the rules yet: {overview.servers_behind.join(', ')}. They get them when they connect.</p>{/if}
				<GuardRules service="" guard={rules} canEdit reload={async () => void (await load())} onsaved={saved} onfail={(m) => void shell?.alert(m)} />
			</Card>
		</div>
	{/if}
</GuardShell>
<GuardStart bind:this={starter} onsaved={saved} onfail={(m) => void shell?.alert(m)} />

<style>
	.steps {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 15rem), 1fr));
		margin: 0 0 1.125rem;
		padding: 0;
		overflow: hidden;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
		counter-reset: s;
		list-style: none;
	}
	.steps li {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		gap: 0.125rem 0.75rem;
		padding: 1rem 1.25rem;
		box-shadow: -1px 0 0 var(--line), 0 -1px 0 var(--line);
	}
	.steps li::before {
		counter-increment: s;
		content: counter(s);
		grid-row: span 2;
		display: grid;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		border: 1px solid var(--line-2);
		border-radius: 50%;
		font-weight: 600;
	}
	.steps b {
		font-weight: 600;
	}
	.steps span {
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.long {
		overflow-wrap: anywhere;
	}
	.chk {
		display: flex;
	}
</style>
