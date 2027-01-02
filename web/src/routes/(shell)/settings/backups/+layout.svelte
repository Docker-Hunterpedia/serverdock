<script lang="ts">
	// Settings > Backups (plan 0027 D1, mockup 03): ServerDock's own backups, in three pages. Overview holds the passphrase,
	// the daily backup and the copies off this server; Storage is the S3 target; Archives lists what is on this server and in
	// the bucket. The three pages share one system.maintenance read and one step-up dialog, so a tab can show a problem.
	import { page } from '$app/state';
	import { onDestroy, onMount, setContext, type Snippet } from 'svelte';
	import Alerts from '../../../../lib/Alerts.svelte';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import StepUpDialog from '../../../../lib/StepUpDialog.svelte';
	import SubPages from '../../../../lib/SubPages.svelte';
	import { setStepUpHandler } from '../../../../lib/api';
	import { MaintView } from '../../../../lib/maintview.svelte';
	let { children }: { children: Snippet } = $props();

	const view = new MaintView();
	setContext('maint', view);
	let alerts: Alerts | undefined = $state();
	let stepUp: StepUpDialog | undefined = $state();
	view.focusAlerts = () => alerts?.focus();
	onMount(() => {
		setStepUpHandler(() => stepUp!.ask(view.stepWhy, view.stepVerb));
		void view.load();
	});
	onDestroy(() => {
		view.abort();
		setStepUpHandler(undefined);
	});

	const path = $derived(page.url.pathname.replace(/\/+$/, ''));
	const sub = $derived(path.endsWith('/storage') ? 'Storage' : path.endsWith('/archives') ? 'Archives' : 'Overview');
	const items = $derived.by(() => {
		const b = view.m?.backup;
		return [
			{ href: '/settings/backups', icon: 'info' as const, label: 'Overview', problem: b && !b.passphrase_set ? ('warn' as const) : undefined },
			{ href: '/settings/backups/storage', icon: 'disk' as const, label: 'Storage', problem: b?.remote?.last_error ? ('error' as const) : b?.remote && !b.remote.target_configured ? ('warn' as const) : undefined },
			{ href: '/settings/backups/archives', icon: 'archive' as const, label: 'Archives', count: b?.archives.length, problem: b?.stale ? ('warn' as const) : undefined }
		];
	});
</script>

<SettingsSection section="Backups" sectionHref="/settings/backups" sub={sub === 'Overview' ? undefined : sub} description="ServerDock backs up its own state (settings, services, secrets, sealed with your passphrase) every day. Database backups are set per database.">
	{#snippet pages()}
		<SubPages section="Backups" {items} current={path === '' ? '/settings/backups' : path} />
	{/snippet}
	<Alerts error={view.error} links={view.links} status={view.status} bind:this={alerts} />
	{@render children()}
</SettingsSection>
<StepUpDialog bind:this={stepUp} />
