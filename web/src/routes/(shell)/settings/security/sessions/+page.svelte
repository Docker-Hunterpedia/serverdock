<script lang="ts">
	import Line from '../../../../../lib/Line.svelte';
	import { screen } from '../../../../../lib/screen.svelte';
	import Card from '../../../../../lib/Card.svelte';
	// Settings > Security > Sessions (mockup 02): who is signed in. "Sign out all other sessions (N)" is above the table and
	// keeps its ConfirmDialog; each row can sign out one session, this device included.
	import { getContext, tick } from 'svelte';
	import { runAction } from '../../../../../lib/api';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import { deviceName, focusAfterRemoval, type SecView } from '../../../../../lib/secview.svelte';
	import { clockText } from '../../../../../lib/overview';
	import { absolute } from '../../../../../lib/time';
	import type { SessionRow } from '../../../../../lib/api';

	const view = getContext<SecView>('sec');
	const sessions = $derived(view.sessions);
	const others = $derived(view.others);

	async function revokeSession(s: SessionRow, index: number) {
		view.begin();
		const device = s.user_agent ? deviceName(s.user_agent) : 'an unknown device';
		const ok = await view.confirm!.ask(
			s.current
				? { title: 'Sign out this device?', lines: [`This is the session you are using (${device}, ${s.ip_key}). You will be signed out and taken to the sign-in page.`], confirm: 'Sign out this device' }
				: { title: 'Sign out this session?', lines: [`${device}, ${s.ip_key}, last active ${absolute(s.last_seen_at)}. It stops working at once.`], confirm: 'Sign out this session' }
		);
		if (!ok) return;
		try {
			await runAction('auth.sessions_revoke', { public_id: s.public_id });
			if (s.current) return void (await view.endSession('signed_out'));
			view.sessions = view.sessions.filter((x) => x.public_id !== s.public_id);
			view.status = 'Session signed out.';
			if (!view.unrecorded) await focusAfterRemoval('sessions', index); // a warning alert keeps focus
		} catch (e) {
			await view.handle(e);
		}
	}
	async function revokeOthers() {
		view.begin();
		const n = others.length;
		if (n === 0) {
			view.status = 'There are no other sessions to sign out.';
			return;
		}
		const ok = await view.confirm!.ask({
			title: 'Sign out all other sessions?',
			lines: [`${n} other ${n === 1 ? 'session' : 'sessions'} will be signed out. This device stays signed in.`],
			confirm: `Sign out ${n} ${n === 1 ? 'session' : 'sessions'}`
		});
		if (!ok) return;
		try {
			await runAction('auth.sessions_revoke', { all_others: true });
			view.sessions = view.sessions.filter((x) => x.current);
			view.status = `${n} ${n === 1 ? 'session' : 'sessions'} signed out.`;
			await tick();
			if (!view.unrecorded) document.getElementById('sessions-heading')?.focus();
		} catch (e) {
			await view.handle(e);
		}
	}
</script>

<div data-table="sessions">
{#snippet signOutOthers()}
	<button type="button" onclick={revokeOthers} aria-disabled={others.length === 0} class="others">
		Sign out all other sessions ({others.length})
	</button>
{/snippet}

<Card id="sessions" headingId="sessions-heading" title="Sessions">
	{#snippet actions()}
		{#if screen.wide}{@render signOutOthers()}{/if}
	{/snippet}
	<ResponsiveTable
		caption="Signed-in sessions"
		hideCaption
		columns={[
			{ key: 'device', label: 'Device' },
			{ key: 'ip', label: 'Address', phone: 'detail' },
			{ key: 'since', label: 'Signed in', phone: 'row' },
			{ key: 'seen', label: 'Last active', phone: 'row' },
			{ key: 'state', label: 'State', phone: 'state' },
			{ key: 'action', label: 'Action', phone: 'actions' }
		]}
		rows={sessions}
		rowKey={(s) => s.public_id}
		rowLabel={(s) => s.user_agent}
		empty="No sessions."
	>
		{#snippet phone(s)}
			<Line facts={[s.ip_key, `signed in ${clockText(s.created_at)}`, `last active ${clockText(s.last_seen_at)}`]}>
				{#snippet name()}<span title={s.user_agent}>{deviceName(s.user_agent)}</span>{/snippet}
				{#snippet badge()}<span><span aria-hidden="true">●</span> {s.current ? 'This device' : 'Active'}</span>{/snippet}
				{#snippet action()}
					<button type="button" class="row-action line-button" onclick={() => revokeSession(s, sessions.indexOf(s))}>
						{#if s.current}Sign out<span class="sr"> this device</span>{:else}Sign out<span class="sr"> session from {s.ip_key}, {deviceName(s.user_agent)}</span>{/if}
					</button>
				{/snippet}
			</Line>
		{/snippet}
		{#snippet cell(s, key)}
			{#if key === 'device'}<span title={s.user_agent}>{deviceName(s.user_agent)}</span>
			{:else if key === 'ip'}{s.ip_key}
			{:else if key === 'since'}<time class="nw" datetime={s.created_at} title={absolute(s.created_at)}>{clockText(s.created_at)}</time>
			{:else if key === 'seen'}<time class="nw" datetime={s.last_seen_at} title={absolute(s.last_seen_at)}>{clockText(s.last_seen_at)}</time>
			{:else if key === 'state'}<span aria-hidden="true">●</span> {s.current ? 'This device' : 'Active'}
			{:else}
				<button type="button" class="row-action" onclick={() => revokeSession(s, sessions.indexOf(s))}>
					{#if s.current}Sign out this device{:else}Sign out<span class="sr"> session from {s.ip_key}, {deviceName(s.user_agent)}</span>{/if}
				</button>
			{/if}
		{/snippet}
	</ResponsiveTable>
{#if !screen.wide}<div class="last">{@render signOutOthers()}</div>{/if}
</Card>
</div>

<style>
	.last {
		margin-top: 0.75rem;
	}
	.last button {
		width: 100%;
	}
</style>
