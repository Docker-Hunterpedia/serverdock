<script lang="ts">
	// Settings > Security > Overview (plan 0027 D1): the panel certificate warning, the re-secure checklist (plan 0006 D14) and
	// the state of each part of the account, each with a link to its page.
	import { getContext, tick } from 'svelte';
	import Card from '../../../../lib/Card.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { runAction, withStepUp } from '../../../../lib/api';
	import { isAdmin, me } from '../../../../lib/me.svelte';
	import { panelStatus } from '../../../../lib/domains';
	import type { SecView } from '../../../../lib/secview.svelte';
	import { absolute, daysUntil } from '../../../../lib/time';

	const view = getContext<SecView>('sec');
	const checklist = $derived(view.checklist);
	const onChecklistDomain = $derived(!!checklist && location.hostname === checklist.domain);
	// Where each checklist step is now: the credential forms are on Password and 2FA, anything else on This server.
	const TARGETS: Record<string, string> = { 'auth.totp_reenroll_begin': 'totp-heading', 'auth.password_change': 'password-heading', 'auth.recovery_regenerate': 'codes-heading' };
	const pathOf = (target: string) => (target === 'panel-heading' ? '/settings/security/server' : `/settings/security/sign-in#${target}`);
	const certDays = $derived(view.cert ? daysUntil(view.cert.not_after) : 0);
	const certWarn = $derived(!!view.cert && certDays < 60);

	async function dismissChecklist() {
		const ok = await view.confirm?.ask({
			title: 'Dismiss the checklist?',
			lines: ['This hides the steps without doing them. Your authenticator, password and recovery codes stay as they are, and they were set up over a connection someone on your network could have watched. ServerDock records that you dismissed it.'],
			confirm: 'Dismiss the checklist'
		});
		if (!ok) return;
		view.begin();
		try {
			view.stepUpVerb = 'Dismiss the checklist';
			await withStepUp(() => runAction('auth.totp_reenrol_dismiss'));
			view.stepUpVerb = 'Confirm';
			view.panel = await panelStatus().catch(() => undefined);
			view.status = 'The checklist was dismissed.';
			await tick();
			document.getElementById('overview-heading')?.focus();
		} catch (e) {
			await view.handle(e);
		}
	}
</script>

<!-- Always in the page, filled once the certificate is known, so the warning is announced. -->
<div role="status" class="cert-status">
	{#if view.cert && certWarn}
		<p class="warn">
			<StatusIcon name="warn" />
			The panel certificate {certDays < 0 ? 'has expired' : `expires in ${certDays} ${certDays === 1 ? 'day' : 'days'}`} ({absolute(view.cert.not_after)}). ServerDock renews it when it starts: restart ServerDock soon.
		</p>
	{/if}
</div>

{#if checklist}
	<section aria-labelledby="checklist-h" data-testid="checklist">
		<h2 id="checklist-h" tabindex="-1">Make your sign-in safe again</h2>
		<p>Your sign-in was set up over a self-signed connection, which someone on the network could have watched. {onChecklistDomain ? `At https://${checklist.domain}:` : `You are on ${location.host}. Each link opens https://${checklist.domain} in this tab, where you sign in again and do the step there.`}</p>
		<ul class="checklist">
			{#each checklist.items ?? [] as it (it.action)}
				{const target = $derived(TARGETS[it.action] ?? 'panel-heading')}
				<li>
					{#if onChecklistDomain}
						<a href={pathOf(target)}>{it.label}</a>
					{:else}
						<a href="https://{checklist.domain}{pathOf(target)}">{it.label} at {checklist.domain}</a>
					{/if}
				</li>
			{/each}
		</ul>
		<div class="actions"><button type="button" onclick={dismissChecklist}>Dismiss this checklist</button></div>
	</section>
{/if}

<h2 id="overview-heading" tabindex="-1" class="sr">Overview</h2>
<div class="stack">
	<Card id="ov-signin" title="Sign-in">
		<p class="who">Signed in as <strong>{me.username}</strong>, {isAdmin() ? 'an administrator' : 'a member'}.</p>
		<ul class="plain" role="list">
			<li>Two-factor: <strong>on</strong>. A code is asked at sign-in, and again only to change how you sign in{isAdmin() ? ", who administers, the panel's address or the backup passphrase, or to open a shell on the server" : ''}. <a href="/settings/security/sign-in">Password and 2FA</a></li>
			<li>Recovery codes: <strong>{view.info?.recovery_codes_left ?? 0}</strong> unused. <a href="/settings/security/sign-in#codes-heading">Make new codes</a></li>
			<li><a href="/settings/security/passkeys">Passkeys</a></li>
		</ul>
	</Card>
	<Card id="ov-access" title="Sessions and tokens">
		<ul class="plain" role="list">
			<li><a href="/settings/security/sessions">Sessions</a>: {view.sessions.length} signed in, {view.others.length} other {view.others.length === 1 ? 'device' : 'devices'}.</li>
			<li><a href="/settings/security/tokens">API tokens</a>: {view.activeTokens} active.</li>
		</ul>
	</Card>
	{#if isAdmin()}
		<Card id="ov-server" title="This server">
			<p>The panel certificate fingerprint and when the admin was created. <a href="/settings/security/server">Open This server</a></p>
		</Card>
	{/if}
</div>

<style>
	h2:focus {
		outline: none;
	}
	.checklist li {
		margin: 0 0 0.25rem;
	}
	.checklist a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
	}
	.warn {
		border: 2px solid var(--text);
		border-radius: 0.75rem;
		padding: 0.75rem 1rem;
		margin: 0 0 1.125rem;
		background: var(--surface);
	}
	.who {
		margin: 0 0 0.5rem;
		overflow-wrap: anywhere;
	}
	.plain {
		list-style: none;
		margin: 0;
		padding: 0;
	}
	.plain li {
		margin: 0 0 0.375rem;
	}
</style>
