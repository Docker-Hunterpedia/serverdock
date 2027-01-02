<script lang="ts">
	// What visitors meet before the app (plan 0037): path redirects, logins and the maintenance page. Read once with the page; every
	// change applies at once, for all of the app's domains and its public port.
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, runAction, actionCall, type ActionInput, type ActionName } from './api';
	import { isAdmin } from './me.svelte';
	import type { components } from './api-types';
	import Card from './Card.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Dialog from './Dialog.svelte';
	import Field from './Field.svelte';
	import GuideLink from './GuideLink.svelte';
	import PasswordField from './PasswordField.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { loadErrorMessage, notDone } from './services';
	import type { ServiceCtx } from './servicectx.svelte';
	import { docUrl } from './site';
	import { absolute } from './time';

	type Site = components['schemas']['ServicesSiteOutput'];
	type Change = { site: Site; applied: boolean; notice?: string };
	let { ctx }: { ctx: ServiceCtx } = $props();
	let site: Site | undefined = $state();
	let loadError = $state('');
	let message = $state('');
	let confirmDialog: ConfirmDialog | undefined = $state();
	const ctrl = new AbortController();

	export async function load() {
		try {
			site = await runAction<Site>('services.site', { service: ctx.ref }, ctrl.signal);
			message = site.message ?? '';
			loadError = '';
		} catch (e) {
			loadError = (await loadErrorMessage(e)) ?? '';
		}
	}
	onMount(() => void load());
	onDestroy(() => ctrl.abort());

	/** Runs one change; the error goes to `inDialog` when a dialog is open, else to the page's alert. True when it was saved. */
	async function change<N extends ActionName>(name: N, input: Omit<ActionInput<N>, 'service'>, done: string, inDialog?: (m: string) => void): Promise<boolean> {
		const end = ctx.begin('Saving…');
		if (!end) return false;
		try {
			const out = await runAction<Change>(...actionCall(name, { service: ctx.ref, ...input } as ActionInput<N>));
			site = out.site;
			if (ctx.service) ctx.service = { ...ctx.service, maintenance: site.maintenance, protected: site.logins.length > 0 };
			ctx.say(out.applied ? done : out.notice || 'Saved, but the proxy does not serve it yet.');
			return true;
		} catch (e) {
			if (inDialog && e instanceof ApiError && e.status !== 401) {
				ctx.clearMessages();
				inDialog(notDone('Not saved: ', e));
			} else await ctx.fail(e);
			return false;
		} finally {
			end();
		}
	}

	// ---- maintenance ----
	async function maintain(on: boolean) {
		if (on && !(await confirmDialog?.ask({ title: `Show the maintenance page on ${ctx.ref}?`, lines: ['Visitors see your message instead of the app, on every domain and on its public port. The app keeps running behind it.'], confirm: 'Show the page' }))) return;
		await change('services.set_maintenance', { on, message: message.trim() }, on ? 'The maintenance page is on.' : 'The maintenance page is off. Visitors see the app again.');
	}

	// ---- logins ----
	let loginDialog: Dialog | undefined = $state();
	let who = $state('');
	let username = $state('');
	let password = $state('');
	let error = $state('');
	function openLogin(name = '') {
		who = username = name;
		password = error = '';
		loginDialog?.open();
	}
	async function saveLogin(e: SubmitEvent) {
		e.preventDefault();
		const u = username.trim();
		error = !u || u.includes(':') ? 'Enter a username without a colon.' : [...password].length < 8 ? 'Enter a password of at least 8 characters.' : '';
		if (error) return;
		const first = !site?.logins.length;
		if (await change('services.set_login', { username: u, password }, who ? `The new password of ${u} works now.` : first ? `Only ${u} can open the app now.` : `${u} can open the app now.`, (m) => (error = m))) loginDialog?.close();
	}
	async function removeLogin(name: string) {
		const last = site?.logins.length === 1;
		if (
			await confirmDialog?.ask({
				title: last ? `Open ${ctx.ref} to everyone?` : `Remove the login of ${name}?`,
				lines: [last ? `${name} is the last login. Without one, anyone who can reach the app can open it.` : `${name} can no longer open the app. A connection that is open now, such as a live view, ends when it is closed.`],
				confirm: last ? 'Remove it and open the app' : 'Remove login',
				danger: true
			})
		)
			await change('services.remove_login', { username: name, ...(last ? { open_site: true } : {}) }, last ? 'The app is open to everyone.' : `The login of ${name} was removed.`);
	}

	// ---- redirects ----
	let redirectDialog: Dialog | undefined = $state();
	let from = $state('');
	let to = $state('');
	let permanent = $state(false);
	function openRedirect() {
		from = to = error = '';
		permanent = false;
		redirectDialog?.open();
	}
	async function saveRedirect(e: SubmitEvent) {
		e.preventDefault();
		const [f, t] = [from.trim(), to.trim()];
		error = !f.startsWith('/') ? 'The old path starts with /, for example /old-page.' : !/^(\/|https:\/\/)/.test(t) ? 'The new address starts with / or https://.' : '';
		if (error || !site) return;
		if (await change('services.set_redirects', { redirects: [...site.redirects, { from: f, to: t, permanent }] }, `${f} now sends visitors to ${t}.`, (m) => (error = m))) redirectDialog?.close();
	}
	const removeRedirect = async (f: string) => {
		await change('services.set_redirects', { redirects: site!.redirects.filter((r) => r.from !== f) }, `The redirect from ${f} was removed.`);
		await tick();
		document.getElementById('redir-title')?.focus();
	};
</script>

<ConfirmDialog bind:this={confirmDialog} />

{#if !site}
	<div class="stack"><p class="note">{#if loadError}<span aria-hidden="true">◌</span> Status unknown: could not load the redirects, logins and maintenance page. {loadError} <button type="button" onclick={load}>Try again</button>{:else}Loading the redirects, logins and maintenance page…{/if}</p></div>
{:else}
	<Card id="logins" title="Password protection" landmark={false}>
		{#snippet actions()}{#if isAdmin()}<button type="button" onclick={() => openLogin()}>Add login</button>{/if}{/snippet}
		{#if !isAdmin()}<p class="hint">Changing logins needs an administrator.</p>{/if}
		{#if site.logins.length}
			<p class="hint">Only these people can open the app. Each has their own password.</p>
			{#if site.plain_http}<p><StatusIcon name="warn" /> The app also has a public port, which has no encryption: a password typed there can be read on the way. Use the domain, or stop exposing the port in Settings.</p>{/if}
			<ul class="rows act" role="list">
				{#each site.logins as l (l.username)}
					<li>
						<span><strong>{l.username}</strong><span class="small">Password set {absolute(l.updated_at)}</span></span>
						{#if isAdmin()}<span class="acts">
							<button type="button" onclick={() => openLogin(l.username)}>New password<span class="sr"> for {l.username}</span></button>
							<button type="button" onclick={() => removeLogin(l.username)}>Remove<span class="sr"> {l.username}</span></button>
						</span>{/if}
					</li>
				{/each}
			</ul>
		{:else}
			<p class="hint">Off: anyone can open the app. {isAdmin() ? 'Add a login to ask every visitor for a username and password, for example on a test site.' : ''}</p>
		{/if}
	</Card>

	<Card id="redir" title="Redirects" landmark={false} subpage>
		{#snippet actions()}{#if isAdmin()}<button type="button" onclick={openRedirect}>Add redirect</button>{/if}{/snippet}
		{#if !isAdmin()}<p class="hint">Changing redirects needs an administrator.</p>{/if}
		{#if site.redirects.length}
			<ul class="rows act" role="list">
				{#each site.redirects as r (r.from)}
					<li>
						<span><code>{r.from}</code> <span aria-hidden="true">→</span><span class="sr">goes to</span> <code>{r.to}</code><span class="small">{r.permanent ? 'Permanent' : 'Temporary'}</span></span>
						{#if isAdmin()}<button type="button" onclick={() => removeRedirect(r.from)}>Remove<span class="sr"> the redirect from {r.from}</span></button>{/if}
					</li>
				{/each}
			</ul>
		{:else}
			<p class="hint">{isAdmin() ? "Send an old page to a new one. To send a whole domain to another, such as www to the main one, open that domain's Details." : 'None.'}</p>
		{/if}
	</Card>

	<Card id="maint" title="Maintenance page" landmark={false}>
		{#snippet actions()}<GuideLink href={docUrl('guides/when-an-app-is-not-available/')} about="when an app is not available" />{/snippet}
		<p class="hint">{site.maintenance ? 'On: visitors see this message instead of the app. The app keeps running.' : 'Off. Turn it on to show visitors a message instead of the app while you work on it.'}</p>
		<Field id="maint-message" label="Message (optional)" bind:value={message} maxlength={500} hint="Shown as plain text. Empty shows “We're doing some maintenance and will be back soon.”" />
		<div class="actions">
			{#if site.maintenance}
				<button type="button" class="primary" onclick={() => maintain(false)}>Turn off</button>
				{#if message.trim() !== (site.message ?? '')}<button type="button" onclick={() => change('services.set_maintenance', { on: true, message: message.trim() }, 'The new message is shown.')}>Save message</button>{/if}
			{:else}
				<button type="button" onclick={() => maintain(true)}>Turn on…</button>
			{/if}
		</div>
	</Card>
{/if}

<Dialog bind:this={loginDialog} title={who ? `New password for ${who}` : 'Add a login'} onclose={() => (password = '')}>
	<form novalidate onsubmit={saveLogin}>
		{#if error}<p class="error" role="alert">{error}</p>{/if}
		{#if !who}
			{#if !site?.logins.length}<p>The first login closes the app to everyone else, on every domain and on its public port.</p>{/if}
			<Field id="login-name" label="Username" bind:value={username} maxlength={64} autocomplete="off" />
		{/if}
		<PasswordField id="login-pw" label="Password" bind:value={password} autocomplete="new-password" hint="At least 8 characters. It is not shown again, so give it to the person now." />
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={ctx.busy ? 'true' : undefined}>{who ? 'Set password' : 'Add login'}</button>
			<button type="button" onclick={() => loginDialog?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={redirectDialog} title="Add a redirect">
	<form novalidate onsubmit={saveRedirect}>
		{#if error}<p class="error" role="alert">{error}</p>{/if}
		<Field id="redir-from" label="Old path" bind:value={from} hint="Exactly this path, for example /old-page." />
		<Field id="redir-to" label="Send visitors to" bind:value={to} hint="A path such as /new-page, or a full https:// address." />
		<label class="chk"><input type="checkbox" bind:checked={permanent} /> Permanent</label>
		<p class="hint">Browsers and search engines remember a permanent redirect, even after you remove it here.</p>
		<div class="actions">
			<button type="submit" class="primary" aria-disabled={ctx.busy ? 'true' : undefined}>Add redirect</button>
			<button type="button" onclick={() => redirectDialog?.close()}>Cancel</button>
		</div>
	</form>
</Dialog>
