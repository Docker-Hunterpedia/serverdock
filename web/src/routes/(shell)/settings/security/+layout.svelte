<script lang="ts">
	// Settings > Security (plan 0027 D1, mockup 02): six pages that share one read of who is signed in, the sessions and the
	// tokens, one alert and one step-up dialog. Overview is the checklist and the status; the others are one job each.
	import { page } from '$app/state';
	import { onDestroy, onMount, setContext, type Snippet } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import SubPages from '../../../../lib/SubPages.svelte';
	import { setAuditHandler, setStepUpHandler } from '../../../../lib/api';
	import { closed, isAdmin } from '../../../../lib/me.svelte';
	import { SecView } from '../../../../lib/secview.svelte';
	let { children }: { children: Snippet } = $props();

	const view = new SecView();
	setContext('sec', view);
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	view.focusAlerts = () => alerts?.focus();
	onMount(() => {
		view.confirm = confirm;
		setStepUpHandler(() => stepUp!.ask('', view.stepUpVerb));
		setAuditHandler(() => view.auditWarning());
		void view.load();
	});
	onDestroy(() => {
		setStepUpHandler(undefined);
		setAuditHandler(undefined);
	});

	const path = $derived(page.url.pathname.replace(/\/+$/, ''));
	const NAMES: Record<string, string> = { sessions: 'Sessions', tokens: 'API tokens', passkeys: 'Passkeys', 'sign-in': 'Password and 2FA', server: 'This server' };
	const sub = $derived(NAMES[path.split('/')[3] ?? ''] as string | undefined);
	const all = $derived([
		{ href: '/settings/security', icon: 'info' as const, label: 'Overview', problem: view.checklist ? ('warn' as const) : undefined },
		{ href: '/settings/security/sessions', icon: 'monitor' as const, label: 'Sessions', count: view.loaded ? view.sessions.length : undefined },
		{ href: '/settings/security/tokens', icon: 'key' as const, label: 'API tokens', count: view.loaded ? view.activeTokens : undefined },
		{ href: '/settings/security/passkeys', icon: 'unlock' as const, label: 'Passkeys' },
		{ href: '/settings/security/sign-in', icon: 'lock' as const, label: 'Password and 2FA' },
		{ href: '/settings/security/server', icon: 'servers' as const, label: 'This server', problem: view.cert && Date.parse(view.cert.not_after) - Date.now() < 60 * 864e5 ? ('warn' as const) : undefined }
	]);
	const items = $derived(all.filter((it) => !closed(it.href)));
</script>

<SettingsSection section="Security" sectionHref="/settings/security" {sub} description="Password, two-factor, passkeys, sessions{isAdmin() ? ", API tokens and this server's certificate" : ' and API tokens'}.">
	{#snippet pages()}
		<SubPages section="Security" {items} current={path || '/settings/security'} />
	{/snippet}
	<Alerts bind:this={alerts} error={view.error} links={view.links} status={view.status} />
	{#if !view.loaded && !view.error}<p>Loading…</p>{/if}
	{#if view.loaded && view.info}
		{@render children()}
	{/if}
</SettingsSection>
<ConfirmDialog bind:this={confirm} />
<StepUpDialog bind:this={stepUp} />
