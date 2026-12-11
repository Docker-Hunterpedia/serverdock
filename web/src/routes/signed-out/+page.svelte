<script lang="ts">
	import StatusIcon from '../../lib/StatusIcon.svelte';
	import { page } from '$app/state';
	import { flash } from '../../lib/flow.svelte';
	import AuthCard from '../../lib/AuthCard.svelte';
	import PageHeading from '../../lib/PageHeading.svelte';

	const reasons: Record<string, string> = {
		signed_out: 'You signed out.',
		idle: 'You were signed out after 12 hours without activity.',
		expired: 'You were signed out because the 7-day session limit was reached.',
		step_up: 'You were signed out after too many wrong confirmation codes.',
		credentials: 'You were signed out because your password or authenticator changed.',
		revoked: 'This session was ended from another device.',
		ended: 'Your session ended or you are not signed in.'
	};
	// Set by the action that ended the session (password or authenticator change).
	const unrecorded = flash.audit === 'unrecorded';
	flash.audit = undefined;
	const reason = $derived(page.url.searchParams.get('reason') ?? 'ended');
	const text = $derived(reasons[reason] ?? reasons.ended);
</script>

<svelte:head>
	<title>Signed out · ServerDock</title>
</svelte:head>

<AuthCard>
	<PageHeading>Signed out</PageHeading>
	<p id="why" class="lede">{text}</p>
	{#if unrecorded}
		<p role="alert" class="audit-warning"><StatusIcon name="error" /> The audit record for the change that signed you out could not be written. It went through, but check the server's disk and logs.</p>
	{/if}
	<p class="submit"><a class="button primary block" href="/login">Sign in again</a></p>
</AuthCard>
