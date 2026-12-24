<script lang="ts">
	// ShieldDock > App protection (plan 0040, G): every protected app as its server confirmed it,
	// Under attack, the rules for all apps and the settings of the request logs.
	import { onDestroy, onMount } from 'svelte';
	import { ApiError, runAction } from '../../../../lib/api';
	import type { components } from '../../../../lib/api-types';
	import Card from '../../../../lib/Card.svelte';
	import GuardAttack from '../../../../lib/GuardAttack.svelte';
	import GuardRules from '../../../../lib/GuardRules.svelte';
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
	let services: string[] = $state([]);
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
			const out = await guardChange<{ notice?: string }>('guard.settings_set', { version: overview!.rules_version, log_mb: Number(logMB), member_addresses: members }, 'to change who sees visitor addresses', 'Save');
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

	const appOf = (service: string) => overview?.apps.find((a) => a.service === service);
	const [project, name] = $derived(chosen.split('/'));
	const who = $derived(people.filter((p) => p.role === 'member'));
	const tokens = $derived(people.reduce((n, p) => n + p.tokens, 0));
	const columns = [
		{ key: 'app', label: 'App' },
		{ key: 'server', label: 'Server' },
		{ key: 'state', label: 'State' },
		{ key: 'attack', label: 'Under attack' }
	];
</script>

<svelte:head><title>App protection · ShieldDock · ServerDock</title></svelte:head>

<GuardShell bind:this={shell} title="App protection" sub="What protects your apps, as their servers confirmed it." onrefresh={() => load(true)}>
	{#if !overview || !rules}
		<p class="note">{failed ? '◌ Status unknown: could not load. Use Refresh to try again.' : 'Loading…'}</p>
	{:else}
		<div class="stack">
			{#if failed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load again. What is shown may be out of date.</p>{/if}
			<Card id="apps" title="Protected apps" testid="protected-apps">
				<ResponsiveTable caption="Protected apps" hideCaption {columns} rows={overview.apps} rowKey={(a: App) => a.service} rowLabel={(a: App) => a.service} empty="No app is protected. Open a service's Protection tab.">
					{#snippet cell(a: App, key: string)}
						{#if key === 'app'}<a class="long" href="/services/{a.service.split('/').map(encodeURIComponent).join('/')}/protection">{a.service}</a>
						{:else if key === 'server'}{a.server || 'this server'}
						{:else if key === 'state'}<span class="long" data-state={a.status.state}><span aria-hidden="true">{stateMark(a.status.state).symbol}</span> {stateMark(a.status.state).word}{a.status.reason ? `: ${a.status.reason}` : ''}</span>
						{:else}{a.attack_until ? `Until ${absolute(a.attack_until)}` : 'Off'}{/if}
					{/snippet}
				</ResponsiveTable>
				<p class="small">{RESTART_SENTENCE}</p>
			</Card>

			<Card id="attack" title="Under attack">
				{#if !services.length}<p>There is no app yet.</p>
				{:else}
					<div class="field">
						<label for="attack-app">App</label>
						<select id="attack-app" bind:value={chosen}>{#each services as s (s)}<option value={s}>{s}</option>{/each}</select>
					</div>
					<GuardAttack service={chosen} until={appOf(chosen)?.attack_until} off={!!appOf(chosen) && consoleOff(appOf(chosen)!.status)} canEdit onsaved={saved} onfail={(m) => void shell?.alert(m)} />
					<p><a href="/services/{encodeURIComponent(project)}/{encodeURIComponent(name)}/protection">Open its Protection tab</a> for limits, rules, bans and the browser check.</p>
				{/if}
			</Card>

			<Card id="all-rules" title="Rules for all apps" testid="all-rules">
				<GuardStatus status={overview.rules_status} testid="rules-state" />
				{#if overview.servers_behind.length}<p class="unknown-note" data-testid="servers-behind">These servers do not have the rules yet: {overview.servers_behind.join(', ')}. They get them when they connect.</p>{/if}
				<GuardRules service="" guard={rules} canEdit reload={async () => void (await load())} onsaved={saved} onfail={(m) => void shell?.alert(m)} />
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
	{/if}
</GuardShell>

<style>
	.long {
		overflow-wrap: anywhere;
	}
	.chk {
		display: flex;
	}
</style>
