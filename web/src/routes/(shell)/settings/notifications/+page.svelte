<script lang="ts">
	import Line from '../../../../lib/Line.svelte';
	import RefreshButton from '../../../../lib/RefreshButton.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	// Settings > Notifications (plan 0011 step 2, plan 0038 C): where alerts are sent, for which projects and apps, and the
	// recent alerts. Secrets (webhook URLs, keys, tokens, the SMTP password) are stored encrypted and never shown
	// again: Edit keeps them unless new ones are typed.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, runAction, signedOutReason } from '../../../../lib/api';
	import Alerts from '../../../../lib/Alerts.svelte';
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import Dialog from '../../../../lib/Dialog.svelte';
	import ConfirmDialog from '../../../../lib/ConfirmDialog.svelte';
	import Field from '../../../../lib/Field.svelte';
	import GuideLink from '../../../../lib/GuideLink.svelte';
	import { docUrl } from '../../../../lib/site';
	import SettingsSection from '../../../../lib/SettingsSection.svelte';
	import ResponsiveTable from '../../../../lib/ResponsiveTable.svelte';
	import { listProjects, listServices, loadErrorMessage } from '../../../../lib/services';
	import { absolute } from '../../../../lib/time';
	import { ALERT_WORDS, KIND_WORDS, channelTarget, type AlertRow, type Channel, type ChannelSet, type TestResult } from '../../../../lib/observe';

	let channels: Channel[] | undefined = $state();
	let recent: AlertRow[] | undefined = $state();
	let loadError: string | null = $state(null);
	let status = $state('');
	let alert: string | null = $state(null);
	let links: { id: string; text: string }[] = $state([]);
	let alerts: Alerts | undefined = $state();
	let dlg: Dialog | undefined = $state();
	let dlgAlerts: Alerts | undefined = $state();
	let savedFocus = false;
	let confirmDialog: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;

	let mode = $state<'closed' | 'add' | 'edit'>('closed');
	let kind = $state('webhook');
	let name = $state('');
	let url = $state('');
	let signingKey = $state('');
	let botToken = $state('');
	let chatID = $state('');
	let smtpHost = $state('');
	let smtpPort = $state('587');
	let username = $state('');
	let password = $state('');
	let from = $state('');
	let to = $state('');
	let server = $state('');
	let topic = $state('');
	let token = $state('');
	let userKey = $state('');
	let projects: string[] = $state([]);
	let picked: string[] = $state([]);
	/** Every app, as <project>/<service>, and those ticked in the form. */
	let apps: string[] = $state([]);
	let pickedApps: string[] = $state([]);
	/** The edited channel is limited, and nothing it was limited to exists any more. */
	let emptied = $state(false);
	/** Ticked in the open form and deleted since: they are unticked, and named. */
	let dropped: string[] = $state([]);
	let disabled = $state(false);
	/** Also told when a deploy starts and how it ends (plan 0067). */
	let deploys = $state(false);
	let hadSecret = $state(false);
	let replaceSecret = $state(false);
	let errors: Record<string, string> = $state({});
	let busy = $state(false);
	let testing = $state('');
	let opener: HTMLElement | null = null;

	async function load(announce = false) {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const [l, r, p, sv] = await Promise.all([
				runAction<{ channels: Channel[] }>('notify.list', {}, c.signal),
				runAction<{ alerts: AlertRow[] }>('alerts.recent', {}, c.signal),
				listProjects(c.signal),
				listServices(c.signal)
			]);
			if (c !== ctrl) return;
			channels = l.channels;
			recent = r.alerts;
			projects = p;
			apps = sv.map((x) => `${x.project}/${x.name}`).sort();
			if (mode !== 'closed') untickGone();
			loadError = null;
			if (announce) status = `Updated. ${l.channels.length} ${l.channels.length === 1 ? 'channel' : 'channels'}, ${r.alerts.length} recent ${r.alerts.length === 1 ? 'alert' : 'alerts'}.`;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) loadError = msg;
		}
	}
	/** A box that is gone cannot be unticked by hand, and its name would be refused at every save. */
	function untickGone() {
		const gone = [...picked.filter((p) => !projects.includes(p)), ...pickedApps.filter((x) => !apps.includes(x))];
		if (!gone.length) return;
		picked = picked.filter((p) => projects.includes(p));
		pickedApps = pickedApps.filter((x) => apps.includes(x));
		dropped = [...dropped, ...gone];
		if (!picked.length && !pickedApps.length) emptied = true;
	}
	onMount(() => {
		void load();
	});
	onDestroy(() => {
		ctrl?.abort();
	});
	// A change that weakens alerts is announced first to every channel, which can take about 10 seconds.
	const WAIT = ' If this weakens alerts, ServerDock first tells every channel, which can take about 10 seconds.';
	/** What a refused channel write says (Cancelled and 409 "changed meanwhile" included); undefined when the page went to Signed-out. */
	async function refused(err: unknown): Promise<string | undefined> {
		if (!(err instanceof ApiError)) throw err;
		if (err.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(err.code)}`));
		if (err.code === 'network') return `Could not reach the server. The channel may or may not have been changed: use Refresh to check.`;
		if (err.status === 409) void load();
		return `${err.message} Nothing was changed.`;
	}

	const LABELS: Record<string, string> = {
		name: 'Name',
		url: 'Webhook URL',
		signingKey: 'Signing key',
		botToken: 'Bot token',
		chatID: 'Chat id',
		smtpHost: 'SMTP server',
		smtpPort: 'Port',
		username: 'User name',
		password: 'Password',
		from: 'Sender address',
		to: 'Recipients',
		server: 'Server address',
		topic: 'Topic',
		token: 'Application token',
		userKey: 'User or group key'
	};
	/** What the saved secret of each kind is called. */
	const SECRET_WORDS: Record<string, string> = { webhook: 'URL and signing key', telegram: 'bot token', email: 'password', discord: 'URL', slack: 'URL', ntfy: 'topic and token', gotify: 'token', pushover: 'token and user key' };
	const HOOK_HOSTS: Record<string, string> = { discord: 'discord.com', slack: 'hooks.slack.com' };
	const isEmptied = (c: Channel) => !!c.limited && !c.projects?.length && !c.apps?.length;
	/** What no channel would get alerts of, with the form as it is now: a project of which no app is named, else its apps left out. */
	const uncovered = $derived.by(() => {
		const scopes = (channels ?? []).filter((c) => c.enabled && c.has_secret && !(mode === 'edit' && c.name === name)).map((c) => ({ everything: !c.limited && !c.projects?.length && !c.apps?.length, projects: c.projects ?? [], apps: c.apps ?? [] }));
		if (!disabled) scopes.push({ everything: !picked.length && !pickedApps.length, projects: picked, apps: pickedApps });
		if (scopes.some((s) => s.everything)) return [];
		return projects
			.filter((p) => !scopes.some((s) => s.projects.includes(p)))
			.flatMap((p) => {
				const own = apps.filter((x) => x.startsWith(`${p}/`));
				const left = own.filter((x) => !scopes.some((s) => s.apps.includes(x)));
				return left.length === own.length ? [p] : left;
			});
	});
	const idOf = (k: string) => `n-${k}`;

	async function open(m: 'add' | 'edit', c?: Channel) {
		opener = document.activeElement as HTMLElement | null;
		mode = m;
		kind = c?.kind ?? 'webhook';
		name = c?.name ?? '';
		url = signingKey = botToken = password = token = userKey = topic = '';
		server = c?.settings.server ?? '';
		picked = [...(c?.projects ?? [])];
		pickedApps = [...(c?.apps ?? [])];
		emptied = !!c && isEmptied(c);
		dropped = [];
		chatID = c?.settings.chat_id ?? '';
		smtpHost = c?.settings.smtp_host ?? '';
		smtpPort = String(c?.settings.smtp_port ?? 587);
		username = c?.settings.username ?? '';
		from = c?.settings.from ?? '';
		to = (c?.settings.to ?? []).join(', ');
		disabled = c ? !c.enabled : false;
		deploys = c?.deploys ?? false;
		hadSecret = c?.has_secret ?? false;
		replaceSecret = false;
		errors = {};
		alert = null;
		links = [];
		status = '';
		await tick();
		dlg?.open();
	}
	/** The dialog went away (Cancel, Escape or a saved channel): the form is wiped, the secrets with it. */
	async function close() {
		mode = 'closed';
		url = signingKey = botToken = password = token = userKey = topic = '';
		errors = {};
		alert = null;
		links = [];
		if (savedFocus) {
			savedFocus = false;
			await tick();
			alerts?.focusStatus();
		}
	}
	function clear(e: Event) {
		const k = ((e.target as HTMLElement | null)?.id ?? '').replace(/^n-/, '');
		if (k in errors) {
			const { [k]: _gone, ...rest } = errors;
			errors = rest;
		}
	}
	async function fail(text: string, errs: Record<string, string>) {
		errors = errs;
		alert = text;
		links = Object.keys(errs).map((k) => ({ id: idOf(k), text: `${k === 'token' && kind === 'ntfy' ? 'Access token' : LABELS[k]}: ${errs[k]}` }));
		status = '';
		await tick();
		(mode === 'closed' ? alerts : dlgAlerts)?.focus();
	}

	const typingSecret = $derived(mode === 'add' || !hadSecret || replaceSecret);

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const errs: Record<string, string> = {};
		if (!/^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$/.test(name.trim())) errs.name = 'Use 1 to 32 lowercase letters, digits or -, starting with a letter, for example ops.';
		const input: ChannelSet = { name: name.trim(), kind, disabled, projects: picked, ...(pickedApps.length ? { apps: pickedApps } : {}), ...(deploys ? { deploys } : {}) };
		if (kind === 'webhook') {
			if (typingSecret) {
				if (!/^https:\/\/[^\s/]+/.test(url.trim())) errs.url = 'Enter the full https:// address the alerts are posted to.';
				if (signingKey.length < 16) errs.signingKey = 'Use at least 16 characters. The receiver checks each request with it.';
				input.url = url.trim();
				input.signing_key = signingKey;
			} else input.keep_secret = true;
		} else if (kind === 'telegram') {
			if (!/^(-?\d{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$/.test(chatID.trim())) errs.chatID = 'Enter a chat id (a number, negative for a group) or an @channel name.';
			input.chat_id = chatID.trim();
			if (typingSecret) {
				if (!/^\d{1,20}:[A-Za-z0-9_-]{30,64}$/.test(botToken.trim())) errs.botToken = 'Paste the token BotFather gave, for example 123456789:AAH…';
				input.bot_token = botToken.trim();
			} else input.keep_secret = true;
		} else if (HOOK_HOSTS[kind]) {
			if (typingSecret) {
				if (!url.trim().startsWith(`https://${HOOK_HOSTS[kind]}/`)) errs.url = `Paste the webhook address that starts with https://${HOOK_HOSTS[kind]}/`;
				input.url = url.trim();
			} else input.keep_secret = true;
		} else if (kind === 'ntfy' || kind === 'gotify') {
			if (!/^https:\/\/[^\s/?#@]+[^\s?#]*$/.test(server.trim())) errs.server = 'Enter the https:// address of the server.';
			input.server = server.trim();
			if (typingSecret) {
				if (kind === 'ntfy') {
					if (!/^[A-Za-z0-9_-]{1,64}$/.test(topic.trim())) errs.topic = 'Use 1 to 64 letters, digits, - or _.';
					input.topic = topic.trim();
				}
				if (kind === 'gotify' && !token.trim()) errs.token = 'Paste the token of the Gotify application.';
				if (token.trim()) input.token = token.trim();
			} else input.keep_secret = true;
		} else if (kind === 'pushover') {
			if (typingSecret) {
				const key = /^[A-Za-z0-9]{30}$/;
				if (!key.test(token.trim())) errs.token = 'Paste the application token (30 letters and digits).';
				if (!key.test(userKey.trim())) errs.userKey = 'Paste the user or group key (30 letters and digits).';
				Object.assign(input, { token: token.trim(), user_key: userKey.trim() });
			} else input.keep_secret = true;
		} else {
			const port = Number(smtpPort);
			if (!smtpHost.trim()) errs.smtpHost = 'Enter the mail server, for example smtp.example.com.';
			if (!Number.isInteger(port) || port < 1 || port > 65535) errs.smtpPort = 'Use 587 (STARTTLS) or 465 (TLS).';
			const rcpt = to.split(/[\s,]+/).filter(Boolean);
			if (!/^[^\s@<>]+@[^\s@<>]+$/.test(from.trim())) errs.from = 'Enter one e-mail address, for example serverdock@example.com.';
			if (rcpt.length < 1 || rcpt.length > 5 || rcpt.some((a) => !/^[^\s@<>]+@[^\s@<>]+$/.test(a))) errs.to = 'Enter 1 to 5 e-mail addresses, separated by commas.';
			Object.assign(input, { smtp_host: smtpHost.trim(), smtp_port: port, from: from.trim(), to: rcpt });
			if (username.trim()) input.username = username.trim();
			if (typingSecret) {
				if (password && !username.trim()) errs.username = 'A password needs a user name.';
				if (password) input.password = password;
			} else input.keep_secret = true;
		}
		if (Object.keys(errs).length) {
			const n = Object.keys(errs).length;
			await fail(`${n} ${n === 1 ? 'problem' : 'problems'}. Nothing was saved.`, errs);
			return;
		}
		busy = true;
		alert = null;
		links = [];
		status = 'Saving…' + (mode === 'edit' ? WAIT : '');
		try {
			const out = await runAction<{ channel: Channel; notice?: string }>('notify.set', input);
			const was = mode;
			url = signingKey = botToken = password = token = userKey = topic = '';
			savedFocus = true;
			dlg?.close();
			await load();
			status = `${was === 'add' ? 'Added' : 'Saved'} ${out.channel.name}. ${out.notice ?? ''}`.trim();
		} catch (err) {
			status = '';
			const m = await refused(err);
			if (m !== undefined) await fail(m, {});
		} finally {
			busy = false;
		}
	}

	async function test(c: Channel) {
		if (testing) return;
		testing = c.name;
		status = `Sending a test to ${c.name}…`;
		alert = null;
		links = [];
		try {
			const out = await runAction<TestResult>('notify.test', { name: c.name });
			await load();
			if (out.delivered) status = `Test sent to ${c.name}: its server accepted it. Check that it arrived.`;
			else {
				status = '';
				alert = `The test to ${c.name} was not delivered: ${out.error ?? 'unknown reason'}`;
				await tick();
				alerts?.focus();
			}
		} catch (err) {
			status = '';
			if (!(err instanceof ApiError)) throw err;
			if (err.status === 401) {
				await goto(`/signed-out?reason=${signedOutReason(err.code)}`);
				return;
			}
			alert = err.code === 'network' ? 'Could not reach the server. The test may or may not have been sent.' : `The test was not sent: ${err.message}`;
			await tick();
			alerts?.focus();
		} finally {
			testing = '';
		}
	}

	async function remove(c: Channel) {
		const ok = await confirmDialog?.ask({
			title: `Delete the channel ${c.name}?`,
			lines: [`Alerts are no longer sent to ${channelTarget(c)}. Its saved secret is deleted.`],
			confirm: `Delete ${c.name}`,
			danger: true
		});
		if (!ok) {
			status = `Cancelled. ${c.name} was not deleted.`;
			return;
		}
		status = `Deleting ${c.name}…${WAIT}`;
		try {
			await runAction('notify.delete', { name: c.name });
			channels = (channels ?? []).filter((x) => x.name !== c.name);
			status = `Deleted ${c.name}.`;
			await tick();
			alerts?.focusStatus();
		} catch (err) {
			status = '';
			const m = await refused(err);
			if (m === undefined) return;
			alert = m;
			await tick();
			alerts?.focus();
		}
	}

	/** What became of an alert's last send, in words (the Sent column). */
	function delivery(a: AlertRow): { text: string; failed: boolean; earlier?: string } {
		const usable = channels?.some((c) => c.enabled && c.has_secret);
		const earlier = a.last_sent_at ? `Last sent ${absolute(a.last_sent_at)}.` : undefined;
		switch (a.send_state) {
			case 'sent':
				return { text: `Sent ${absolute(a.last_sent_at)}${a.sent_to?.length ? ` to ${a.sent_to.join(', ')}` : ''}`, failed: false, earlier: a.send_error ? `Not delivered to ${a.send_error}` : undefined };
			case 'no_channels':
				return { text: usable ? 'Not sent: no channel covers it' : 'Not sent: no channels', failed: false, earlier };
			case 'failed':
				return { text: `Failed: ${a.send_error || 'every channel refused it'}`, failed: true, earlier };
			case 'digest':
				return { text: 'Held for the daily digest', failed: false, earlier };
			case 'capped':
				return { text: 'Not sent: the limit of 30 alerts an hour was reached', failed: false, earlier };
		}
		return { text: a.last_sent_at ? `Sent ${absolute(a.last_sent_at)}` : 'Not sent', failed: false };
	}

	const channelColumns = [
		{ key: 'name', label: 'Name' },
		{ key: 'kind', label: 'Kind', phone: 'row' },
		{ key: 'target', label: 'Sends to', phone: 'detail' },
		{ key: 'state', label: 'State', phone: 'state' },
		{ key: 'last', label: 'Last send', phone: 'row' },
		{ key: 'actions', label: 'Actions', phone: 'actions' }
	];
	const alertColumns = [
		{ key: 'title', label: 'Alert' },
		{ key: 'kind', label: 'Kind', phone: 'row' },
		{ key: 'when', label: 'Last seen', phone: 'row' },
		{ key: 'count', label: 'Times', phone: 'row' },
		{ key: 'sent', label: 'Sent', phone: 'row' },
		{ key: 'state', label: 'State', phone: 'state' }
	];
</script>

<SettingsSection section="Notifications" />
<p class="note">Where ServerDock sends alerts: a failed deploy, a service that stopped or keeps restarting, high memory or CPU, low disk space and a certificate close to expiry. Each alert is sent at most once an hour, and at most 30 alerts an hour in all. Secrets are stored encrypted and never shown again.</p>

<Alerts error={mode === 'closed' ? alert : null} links={mode === 'closed' ? links : []} {status} bind:this={alerts} />
<ConfirmDialog bind:this={confirmDialog} />

{#if loadError}
	<p class="note"><span aria-hidden="true">◌</span> Status unknown: could not load the notification settings. {loadError}</p>
	<p><button type="button" onclick={() => load(true)}>Try again</button></p>
{:else if channels === undefined}
	<p class="note">Loading the notification settings…</p>
{:else}
	<div class="stack">
		<Card id="channels" title="Channels" testid="channels">
			{#snippet actions()}
				<GuideLink href={docUrl('guides/notifications/')} about="notifications" />
				<RefreshButton onclick={() => load(true)} />
				{#if mode === 'closed'}<button type="button" class="primary" onclick={() => open('add')}>Add channel</button>{/if}
			{/snippet}
			<ResponsiveTable
				hideCaption
				caption="Notification channels"
				columns={channelColumns}
				rows={channels}
				rowKey={(c: Channel) => c.name}
				rowLabel={(c: Channel) => c.name}
				empty="No channels yet. Alerts are shown below but sent nowhere until you add one."
			>
				{#snippet phone(c: Channel)}
					<Line
						about="for {c.name}"
						menu={[{ label: testing === c.name ? 'Sending…' : 'Send test', disabled: !!testing, onpick: () => test(c) }, { label: 'Edit', onpick: () => open('edit', c) }, { label: 'Delete', danger: true, onpick: () => remove(c) }]}
						facts={[KIND_WORDS[c.kind] ?? c.kind, channelTarget(c), c.projects?.length ? `only projects ${c.projects.join(', ')}` : '', c.apps?.length ? `${c.projects?.length ? 'and apps' : 'only apps'} ${c.apps.join(', ')}` : '', c.deploys && 'also told when deploys start and end', c.last_error && c.last_attempt_at ? `failed ${absolute(c.last_attempt_at)}, ${c.last_sent_at ? `last delivered ${absolute(c.last_sent_at)}` : 'never delivered'}` : c.last_sent_at ? `delivered ${absolute(c.last_sent_at)}` : 'never sent']}
					>
						{#snippet name()}{c.name}{/snippet}
						{#snippet badge()}
							{#if !c.has_secret}<Badge icon="error" word="Secret missing" tone="strong" />
							{:else if !c.enabled}<Badge symbol="○" word="Off" />
							{:else if c.last_error}<Badge icon="error" word="Last send failed" tone="strong" />
							{:else}<Badge symbol="●" word="On" />{/if}
						{/snippet}
						{#snippet note()}
							{#if !c.has_secret}<p>Secret missing: save it again.</p>{/if}
							{#if c.last_error}<p>{c.last_error}</p>{/if}
							{#if isEmptied(c)}<p><StatusIcon name="warn" /> Only alerts about the server: its projects and apps are all deleted.</p>{/if}
						{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(c: Channel, key: string)}
					{#if key === 'name'}{c.name}
					{:else if key === 'kind'}{KIND_WORDS[c.kind] ?? c.kind}
					{:else if key === 'target'}<span class="wrap">{channelTarget(c)}</span>{#if c.projects?.length}<span class="small wrap">Only projects: {c.projects.join(', ')}</span>{/if}{#if c.apps?.length}<span class="small wrap">{c.projects?.length ? 'And apps' : 'Only apps'}: {c.apps.join(', ')}</span>{/if}{#if c.deploys}<span class="small">Also told when deploys start and end</span>{/if}{#if isEmptied(c)}<span class="small wrap"><StatusIcon name="warn" /> Only alerts about the server: its projects and apps are all deleted.</span>{/if}
					{:else if key === 'state'}
						{#if !c.has_secret}<Badge icon="error" word="Secret missing: save it again" tone="strong" />
						{:else if !c.enabled}<Badge symbol="○" word="Off" />
						{:else if c.last_error}<Badge icon="error" word="Last send failed" tone="strong" />
						{:else}<Badge symbol="●" word="On" />{/if}
						{#if c.last_error}<span class="small">{c.last_error}</span>{/if}
					{:else if key === 'last'}
						{#if c.last_error && c.last_attempt_at}Failed {absolute(c.last_attempt_at)}<span class="small">{c.last_sent_at ? `Last delivered ${absolute(c.last_sent_at)}` : 'Never delivered'}</span>
						{:else if c.last_sent_at}Delivered {absolute(c.last_sent_at)}
						{:else}Never{/if}
					{:else if key === 'actions'}
						<span class="acts">
							<button type="button" onclick={() => test(c)} aria-disabled={testing ? 'true' : undefined}>{testing === c.name ? 'Sending…' : 'Send test'}<span class="sr"> to {c.name}</span></button>
							<button type="button" onclick={() => open('edit', c)}>Edit<span class="sr"> {c.name}</span></button>
							<button type="button" onclick={() => remove(c)}>Delete<span class="sr"> {c.name}</span></button>
						</span>
					{/if}
				{/snippet}
			</ResponsiveTable>
		</Card>

		<Card id="recent" title="Recent alerts" testid="recent-alerts">
			<ResponsiveTable
				hideCaption
				caption="Recent alerts, newest first"
				columns={alertColumns}
				rows={recent ?? []}
				rowKey={(a: AlertRow) => a.kind + a.title + a.first_at}
				rowLabel={(a: AlertRow) => a.title}
				empty="No alerts yet."
			>
				{#snippet phone(a: AlertRow)}
					{const d = $derived(delivery(a))}
					<Line facts={[ALERT_WORDS[a.kind] ?? a.kind, absolute(a.last_at), a.count > 1 && `${a.count} times`, d.text, d.earlier, a.suppressed > 0 && `${a.suppressed} more not sent (at most one an hour)`]}>
						{#snippet name()}{a.title}{/snippet}
						{#snippet badge()}{#if a.resolved_at}<Badge icon="ok" word="Cleared" />{:else}<Badge icon="warn" word="Open" tone="strong" />{/if}{/snippet}
						{#snippet note()}{#if d.failed}<StatusIcon name="error" /> {/if}{#if a.detail}{a.detail}{/if}{/snippet}
					</Line>
				{/snippet}
				{#snippet cell(a: AlertRow, key: string)}
					{#if key === 'title'}<span class="wrap">{a.title}</span>{#if a.detail}<span class="small wrap">{a.detail}</span>{/if}
					{:else if key === 'kind'}{ALERT_WORDS[a.kind] ?? a.kind}
					{:else if key === 'when'}{absolute(a.last_at)}
					{:else if key === 'count'}{a.count}
					{:else if key === 'sent'}
						{const d = $derived(delivery(a))}
						<span class="wrap">{#if d.failed}<StatusIcon name="error" />{" "}{/if}{d.text}</span>{#if d.earlier}<span class="small wrap">{d.earlier}</span>{/if}{#if a.suppressed > 0}<span class="small">{a.suppressed} more not sent (at most one an hour)</span>{/if}
					{:else if key === 'state'}
						{#if a.resolved_at}<Badge icon="ok" word="Cleared" />{:else}<Badge icon="warn" word="Open" tone="strong" />{/if}
					{/if}
				{/snippet}
			</ResponsiveTable>
		</Card>
	</div>
{/if}

<Dialog bind:this={dlg} title={mode === 'add' ? 'Add a channel' : `Edit ${name}`} onclose={close} wide>
	<Alerts error={alert} {links} bind:this={dlgAlerts} />
	<form novalidate onsubmit={save} oninput={clear}>
						{#if mode === 'add'}
							<fieldset>
								<legend>Kind</legend>
								{#each Object.entries(KIND_WORDS) as [value, word] (value)}
									<label class="chk"><input type="radio" name="kind" {value} bind:group={kind} /> {word}{value === 'webhook' ? ' (signed)' : ''}</label>
								{/each}
							</fieldset>
						{/if}
						<Field id={idOf('name')} label="Name" bind:value={name} autocomplete="off" readonly={mode === 'edit'} error={errors.name} hint={mode === 'edit' ? 'The name cannot be changed.' : 'A short name for this channel, for example ops.'} />
						{#if mode === 'edit' && hadSecret}
							<label class="chk"><input type="checkbox" bind:checked={replaceSecret} /> Replace the saved {SECRET_WORDS[kind]}</label>
						{/if}
						{#if kind === 'webhook'}
							{#if typingSecret}
								<Field id={idOf('url')} label="Webhook URL" bind:value={url} type="url" autocomplete="off" error={errors.url} hint="An https:// address. It is stored encrypted, because many services put a token in it." />
								<Field id={idOf('signingKey')} label="Signing key" bind:value={signingKey} type="password" autocomplete="new-password" error={errors.signingKey} hint="16 characters or more. Each request carries X-ServerDock-Signature: sha256= and the HMAC-SHA256 of the X-ServerDock-Timestamp value, a dot and the body." />
							{/if}
						{:else if kind === 'telegram'}
							<Field id={idOf('chatID')} label="Chat id" bind:value={chatID} autocomplete="off" error={errors.chatID} hint="A number (negative for a group) or an @channel name. Add the bot to the chat first." />
							{#if typingSecret}
								<Field id={idOf('botToken')} label="Bot token" bind:value={botToken} type="password" autocomplete="new-password" error={errors.botToken} hint="From BotFather. Stored encrypted." />
							{/if}
						{:else if HOOK_HOSTS[kind]}
							{#if typingSecret}
								<Field id={idOf('url')} label="Webhook URL" bind:value={url} type="url" autocomplete="off" error={errors.url} hint="From {KIND_WORDS[kind]}, starting with https://{HOOK_HOSTS[kind]}/. Stored encrypted." />
							{/if}
							{#if kind === 'slack'}<p class="note">Slack has no silent messages: quiet alerts arrive like the others.</p>{/if}
						{:else if kind === 'ntfy' || kind === 'gotify'}
							<Field id={idOf('server')} label="Server address" bind:value={server} type="url" autocomplete="off" error={errors.server} hint={kind === 'ntfy' ? 'For example https://ntfy.sh. It must be public.' : 'The https:// address of your Gotify server. It must be public.'} />
							{#if typingSecret}
								{#if kind === 'ntfy'}<Field id={idOf('topic')} label="Topic" bind:value={topic} autocomplete="off" error={errors.topic} hint="On ntfy.sh without an access token, anyone who knows the topic can read and send. Use a long random topic." />{/if}
								<Field id={idOf('token')} label={kind === 'ntfy' ? 'Access token (optional)' : 'Application token'} bind:value={token} type="password" autocomplete="new-password" error={errors.token} hint="Stored encrypted." />
							{/if}
						{:else if kind === 'pushover'}
							{#if typingSecret}
								<Field id={idOf('token')} label="Application token" bind:value={token} type="password" autocomplete="new-password" error={errors.token} hint="Stored encrypted." />
								<Field id={idOf('userKey')} label="User or group key" bind:value={userKey} type="password" autocomplete="new-password" error={errors.userKey} hint="Stored encrypted." />
							{/if}
						{:else}
							<Field id={idOf('smtpHost')} label="SMTP server" bind:value={smtpHost} autocomplete="off" error={errors.smtpHost} />
							<Field id={idOf('smtpPort')} label="Port" bind:value={smtpPort} inputmode="numeric" error={errors.smtpPort} hint="587 needs STARTTLS (ServerDock never sends mail without TLS); 465 uses TLS from the start." />
							<Field id={idOf('username')} label="User name (optional)" bind:value={username} autocomplete="off" error={errors.username} />
							{#if typingSecret}
								<Field id={idOf('password')} label="Password (optional)" bind:value={password} type="password" autocomplete="new-password" error={errors.password} hint="Stored encrypted." />
							{/if}
							<Field id={idOf('from')} label="Sender address" bind:value={from} type="email" autocomplete="off" error={errors.from} />
							<Field id={idOf('to')} label="Recipients" bind:value={to} autocomplete="off" error={errors.to} hint="1 to 5 addresses, separated by commas." />
						{/if}
						<p class="note wrap" role="status">{dropped.length ? `Deleted meanwhile, and no longer ticked: ${dropped.join(', ')}.` : ''}</p>
						{#if projects.length || emptied}
							<p id="n-projects-hint" class="hint">Tick no project and no app to get every alert. Alerts about no app (server, disk, sign-ins) go to every channel; the daily digest and the list of image updates only to channels with nothing ticked. A channel whose projects and apps are all deleted gets only the alerts about the server.</p>
							{#if emptied}<p class="note wrap"><StatusIcon name="warn" /> What this channel was limited to is deleted. Saved with nothing ticked, it gets every alert again.</p>{/if}
							{#if projects.length}
								<fieldset aria-describedby="n-projects-hint">
									<legend>Only for these projects</legend>
									{#each projects as p (p)}
										<label class="chk"><input type="checkbox" value={p} bind:group={picked} /> <span class="wrap">{p}</span></label>
									{/each}
								</fieldset>
							{/if}
							{#if apps.length}
								<fieldset aria-describedby="n-projects-hint">
									<legend>And for these apps</legend>
									{#each apps as x (x)}
										<label class="chk"><input type="checkbox" value={x} bind:group={pickedApps} /> <span class="wrap">{x}</span></label>
									{/each}
								</fieldset>
							{/if}
							<p class="note wrap" role="status">{uncovered.length ? `No channel gets the alerts of: ${uncovered.join(', ')}.` : ''}</p>
						{/if}
						<fieldset>
							<legend>Deploy messages</legend>
							<label class="chk"><input type="checkbox" bind:checked={deploys} aria-describedby="n-deploys-hint" /> Also tell this channel when a deploy starts and how it ends</label>
							<p id="n-deploys-hint" class="hint">For the projects and apps of this channel, rollbacks included. Not for previews or automatic image updates. Sent silently where the service allows it, and not to devices under Settings &gt; Devices.</p>
						</fieldset>
						<label class="chk"><input type="checkbox" bind:checked={disabled} /> Paused: keep the channel but send nothing to it</label>
						<div class="actions">
							<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{busy ? 'Saving…' : mode === 'add' ? 'Add channel' : 'Save changes'}</button>
							<button type="button" onclick={() => dlg?.close()}>Cancel</button>
						</div>
					</form>
</Dialog>

<style>
	fieldset {
		border: 0;
		margin: 0 0 0.75rem;
		padding: 0;
	}
	legend {
		font-weight: 600;
		margin-bottom: 0.25rem;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
	}
	.chk input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
	}
	.wrap {
		overflow-wrap: anywhere;
	}
	.small {
		display: block;
	}
</style>
