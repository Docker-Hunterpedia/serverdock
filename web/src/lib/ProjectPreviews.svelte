<script lang="ts">
	import RefreshButton from './RefreshButton.svelte';
	// The Previews tab of a project (plan 0045 F1, F2; plan 0051 D3): the previews of one project's pull requests, what can be done with each,
	// and their settings. Loaded on navigation and by Refresh; nothing polls.
	import { onDestroy, tick, untrack } from 'svelte';
	import Alerts from './Alerts.svelte';
	import Badge from './Badge.svelte';
	import Card from './Card.svelte';
	import ComposeChanges from './ComposeChanges.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Icon from './Icon.svelte';
	import MenuButton from './MenuButton.svelte';
	import PreviewSettingsForm from './PreviewSettings.svelte';
	import StatusIcon from './StatusIcon.svelte';
	import { ApiError, runAction, signedOutReason } from './api';
	import { beforeNavigate, goto } from '$app/navigation';
	import { listBuilds } from './builds';
	import { copyText } from './copy';
	import { absolute } from './time';
	import { can, isAdmin } from './me.svelte';
	import { ageFacts, canRebuild, isOpen, previewNotes, previewState, commitLink, pullLink, type Preview, type PreviewSettings } from './previews';
	import { listServices, loadErrorMessage, mutationMessage, servicePath, type Service } from './services';

	// The layout of the project keys on the project, so it does not change under this component.
	let { project }: { project: string } = $props();

	let previews: Preview[] | undefined = $state();
	let settings: PreviewSettings | undefined = $state();
	/** Why a failed preview's build failed, in the server's words (a full disk, for one): the preview says only that it did. */
	let said: Record<number, string> = $state({});
	/** For the links to each preview's own services; the page works without them. */
	let services: Service[] = $state([]);
	let loadFailed = $state(false);
	let error: string | null = $state(null);
	let status = $state('');
	/** The field a refusal named, as a link beside the message. */
	let links: { id: string; text: string }[] = $state([]);
	/** What became of a Rebuild, shown beside its button too: in a long list the status line is screens away. */
	let rebuilt: { number: number; refused: boolean; text: string } | undefined = $state();
	let busy = $state(false);
	let settingUp = $state(false);
	/** The preview whose approval is asked for: the dialog says what its commit can reach. */
	let asked: Preview | undefined = $state();
	/** The commit changed while the dialog was open. */
	let moved = $state(false);
	let alerts: Alerts | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();
	let approveDialog: ConfirmDialog | undefined = $state();
	let ctrl: AbortController | undefined;
	let shown = '';

	onDestroy(() => {
		ctrl?.abort();
		shown = '';
		confirmDialog?.close();
	});
	// A question about one project must not stay over the page of another.
	beforeNavigate(() => {
		confirmDialog?.close();
		approveDialog?.close();
	});
	$effect(() => {
		const p = project;
		untrack(() => {
			if (p === shown) return;
			shown = p;
			previews = settings = undefined;
			services = [];
			said = {};
			rebuilt = undefined;
			settingUp = false;
			status = '';
			error = null;
			if (p) void load(false);
		});
	});

	/** False when the read failed; what was read before stays on the page. */
	async function load(announce: boolean): Promise<boolean> {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		const p = project;
		loadFailed = false;
		rebuilt = undefined;
		if (announce) say('Refreshing…');
		try {
			const [l, s] = await Promise.all([
				runAction<{ previews: Preview[] }>('previews.list', { project: p }, c.signal),
				isAdmin() ? runAction<PreviewSettings>('previews.settings_get', { project: p }, c.signal) : undefined
			]);
			if (c !== ctrl) return true;
			previews = l.previews;
			settings = s;
			void readFailedBuilds(l.previews, c);
			void listServices(c.signal).then(
				(all) => c === ctrl && (services = all),
				() => {}
			);
			if (announce) say('Updated.');
			return true;
		} catch (e) {
			if (c !== ctrl) return true;
			const msg = await loadErrorMessage(e);
			if (msg === undefined || c !== ctrl) return true;
			loadFailed = true;
			await fail(msg);
			return false;
		}
	}

	async function readFailedBuilds(list: Preview[], c: AbortController) {
		const found: Record<number, string> = {};
		for (const p of list) {
			const service = p.state === 'failed' && p.preview ? /^([a-z0-9-]+): the build failed$/.exec(p.reason ?? '')?.[1] : undefined;
			if (!service) continue;
			try {
				// Of the applied commit only: an older commit's build says nothing about this one. The list is newest first.
				const newest = (await listBuilds(`${p.preview}/${service}`, c.signal)).find((b) => b.commit && b.commit === p.applied_commit);
				if (newest?.status === 'failed' && newest.reason) found[p.number] = newest.reason;
			} catch {
				/* the preview's own words stay */
			}
		}
		if (c === ctrl) said = found;
	}

	/** After a change, a button that is gone must not leave the focus at the top of the document. */
	async function keepFocus() {
		await tick();
		if (!document.activeElement || document.activeElement === document.body) document.getElementById('c-previews-title')?.focus();
	}

	function say(message: string) {
		error = null;
		links = [];
		status = message;
	}
	async function fail(message: string, at: typeof links = []) {
		links = at;
		status = '';
		error = message;
		await tick();
		alerts?.focus();
	}
	async function failure(e: unknown, nothing = 'Nothing was changed.', field?: { id: string; label: string; message: string }) {
		if (!(e instanceof ApiError)) throw e;
		if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
		if (field) return void (await fail(`${field.label}: ${field.message}`, [{ id: field.id, text: `Go to ${field.label}` }]));
		await fail(mutationMessage(e));
	}

	/** One change at a time; the list is read again after it, also after a refusal. */
	async function change(saying: string, done: string, fn: () => Promise<unknown>) {
		if (busy) return say('Another action is running. Try again when it finishes.');
		const p = shown;
		busy = true;
		say(saying);
		try {
			await fn();
			if (shown !== p) return;
			const read = await load(false);
			if (shown !== p) return;
			say(read ? done : `${done} The list could not be read again.`);
			await keepFocus();
		} catch (e) {
			if (shown !== p) return;
			await load(false);
			if (shown !== p) return;
			await failure(e);
			await keepFocus();
		} finally {
			busy = false;
		}
	}

	/** The address whose copy button was pressed last: the row says how it went, the status line can be screens away. */
	let copied: { address: string; ok: boolean } | undefined = $state();
	async function copy(address: string) {
		const ok = await copyText(`https://${address}`);
		copied = { address, ok };
		// An error on the page stays: copying does not answer it. Emptied first, or the same words are not said twice.
		status = '';
		await tick();
		status = ok ? `Copied https://${address}.` : 'Could not copy. Select the address and copy it yourself.';
	}
	const name = (p: Preview) => `pull request ${p.number}`;
	/** With its project, for what is confirmed. */
	const named = (p: Preview) => `${p.project}, ${name(p)}`;
	const typed = (p: Preview) => `${p.project}-pr-${p.number}`;

	/** Approves the commit the dialog shows, never a newer one: when the server has a newer one, it is shown and asked about again. */
	async function approve(p: Preview) {
		if (busy) return;
		let next = p;
		const at = shown;
		moved = false;
		for (;;) {
			const shownPreview = (asked = { ...next });
			const sha = shownPreview.commit;
			await tick();
			const yes = await approveDialog?.ask({ title: 'Approve this commit', lines: [], confirm: 'Approve this commit' });
			if (shown !== at) return;
			if (!yes) return say('Cancelled. Nothing was approved.');
			let refused = false;
			await change('Approving…', `Approved ${sha.slice(0, 7)} of ${name(p)}. It is not built yet: see its state here.`, async () => {
				try {
					await runAction('previews.approve', { project: p.project, number: p.number, sha });
				} catch (e) {
					refused = e instanceof ApiError && e.status === 409;
					throw e;
				}
			});
			// The list is another project's by now: its pull request of this number is not this one.
			if (shown !== at) return;
			const now = previews?.find((x) => x.number === p.number);
			if (!refused || !now?.needs_approval || now.commit === sha) return void (await keepFocus());
			next = now;
			moved = true;
		}
	}
	async function rebuild(p: Preview) {
		rebuilt = undefined;
		if (busy) return;
		const at = shown;
		const ok = await confirmDialog?.ask({
			title: `Rebuild the preview of ${named(p)}?`,
			lines: ['Its commit is built and deployed again. What the commit downloads while it builds is downloaded again.'],
			confirm: 'Rebuild'
		});
		if (shown !== at) return;
		if (!ok) return say('Cancelled. Nothing was rebuilt.');
		let refused = true;
		await change('Asking for a rebuild…', `The preview of ${name(p)} is being made again.`, async () => {
			await runAction('previews.rebuild', { project: p.project, number: p.number });
			refused = false;
		});
		// Seen, not said: the status line or the alert has said it.
		if (shown === at) rebuilt = { number: p.number, refused, text: refused ? `Not rebuilt: ${error}` : status };
	}
	const ask = (p: Preview) =>
		runAction('previews.remove', { project: p.project, number: p.number }, undefined, typed(p));
	const numbers = (n: number[]) => `pull request${n.length === 1 ? '' : 's'} ${n.join(', ')}`;
	const removeLines = 'Its services are deleted with their volumes and data. This cannot be undone. A push does not bring it back: only reopening the pull request, or Rebuild.';
	async function remove(p: Preview) {
		const at = shown;
		const ok = await confirmDialog?.ask({ title: `Remove the preview of ${named(p)}?`, lines: [removeLines], confirm: 'Remove preview', danger: true });
		if (shown !== at) return;
		if (!ok) return say('Cancelled. Nothing was removed.');
		await change('Asking for the removal…', `Removal of the preview of ${name(p)} was asked for. It is gone when this page says Closed.`, () => ask(p));
	}
	const open = $derived((previews ?? []).filter((p) => isOpen(p) && p.state !== 'removing'));
	async function removeAll() {
		const list = open;
		const at = shown;
		const ok = await confirmDialog?.ask({
			title: `Remove all ${list.length} previews of ${project}?`,
			lines: [`${numbers(list.map((p) => p.number))}.`.replace(/^p/, 'P'), removeLines],
			confirm: 'Remove all',
			danger: true
		});
		if (shown !== at) return;
		if (!ok) return say('Cancelled. Nothing was removed.');
		await removeEach(list);
	}
	/** Each is asked for, also after one is refused; the end names those that were taken and those that were not, and why. */
	async function removeEach(list: Preview[]) {
		if (busy) return say('Another action is running. Try again when it finishes.');
		const at = shown;
		busy = true;
		say('Asking for the removals…');
		const taken: number[] = [];
		/** reason -> the pull requests it kept back */
		const refused = new Map<string, number[]>();
		const keep = (why: string, ...n: number[]) => refused.set(why, [...(refused.get(why) ?? []), ...n]);
		let signedOut: ApiError | undefined;
		try {
			for (const [i, p] of list.entries()) {
				try {
					await ask(p);
					taken.push(p.number);
				} catch (e) {
					if (!(e instanceof ApiError)) throw e;
					if (e instanceof ApiError && e.status === 401) signedOut = e;
					// No session or no connection: the rest would end the same way.
					if (e.status === 401 || e.status === 0) {
						keep(mutationMessage(e), ...list.slice(i).map((x) => x.number));
						break;
					}
					keep(mutationMessage(e), p.number);
				}
				if (shown !== at) return;
			}
			if (signedOut) return await failure(signedOut);
			const read = await load(false);
			if (shown !== at) return;
			const done = taken.length ? `Removal asked for ${numbers(taken)}.` : 'No removal was asked for.';
			if (refused.size) await fail([done, ...[...refused].map(([why, n]) => `Not for ${numbers(n)}: ${why}.`.replace(/\.\.$/, '.'))].join(' '));
			else say(`${done} Each is gone when this page says Closed.${read ? '' : ' The list could not be read again.'}`);
			await keepFocus();
		} finally {
			busy = false;
		}
	}

	/** The ages are as of the last read. */
	const now = $derived(previews ? Date.now() : 0);
	const askedCommit = $derived(asked ? commitLink(settings, asked.commit) : '');
	const plain = $derived((settings?.variables ?? []).filter((v) => !v.secret).map((v) => `${v.service}: ${v.name}`));
	/** A member cannot read the settings, so sees the section and is told there when there is no Compose file. */
	const composed = $derived(!isAdmin() || !!settings?.compose_path);
	const where = $derived(settings?.server ? `the server ${settings.server}` : 'the server previews run on');
</script>



<ConfirmDialog bind:this={confirmDialog} />
<ConfirmDialog bind:this={approveDialog}>
	{#if asked}
		<div data-testid="approve-facts">
			{#if moved}<p class="warn">There is a newer commit than the one you looked at. Nothing was approved. Look at this one before you approve it.</p>{/if}
			<p>Commit <code class="brk">{asked.commit}</code> of {named(asked)}, from a fork or a bot.</p>
			<p>Branch, named by the author: <bdi class="brk">{asked.branch}</bdi></p>
			{#if askedCommit}<p><a href={askedCommit} target="_blank" rel="noopener noreferrer">Look at commit {asked.commit.slice(0, 7)} (opens another site)</a>. That page shows this commit's own changes; earlier commits of the pull request are part of what you approve.</p>{/if}
			<p>This code is a stranger's. While it builds and runs it can reach:</p>
			<ul>
				<li>the preview variables that are not secret: {plain.length ? plain.join(', ') : 'none are set'};</li>
				{#if composed}
					<li>the images and commands of its services, which the Compose file at this commit sets: its author chooses them, and a command runs in the app's own container;</li>
				{:else}
					<li>the start commands of its services, copied from the project;</li>
				{/if}
				<li>the other previews on that server, which run beside it;</li>
				<li>the internet;</li>
				<li>the local network of {where}, and its metadata address (169.254.169.254);</li>
				<li>the processor and memory of {where}.</li>
			</ul>
			<p>It gets no variable marked secret, no git or registry credential and no copy of a database.</p>
			<p>You also approve whatever this commit downloads while it builds and runs. Rebuild downloads it again.</p>
			{#if composed && asked.fork && !asked.approved_commit && !asked.applied_commit}
				<p>What changes in the Compose file is not shown: nothing of a fork is fetched before its commit is approved. Look at the change at your Git host.</p>
			{:else if composed}
				<ComposeChanges {project} number={asked.number} commit={asked.commit} approving />
			{/if}
		</div>
	{/if}
</ConfirmDialog>

<Alerts bind:this={alerts} {status} {error} {links} />

{#snippet refresh()}<RefreshButton onclick={() => void load(true)} />{/snippet}

{#if !previews}
	{#if loadFailed}<p>{@render refresh()}</p>{/if}
	<p class="note">{#if loadFailed}<span aria-hidden="true">◌</span> Status unknown: the previews could not be read.{:else}Loading the previews…{/if}</p>
{:else}
	<!-- A later read that fails keeps what is here: a secret on screen is not shown again. -->
	{#if loadFailed}<p class="note"><span aria-hidden="true">◌</span> Status unknown: the previews could not be read. What is below may be out of date.</p>{/if}
	<div class="stack"><Card landmark={false} subpage id="c-previews" title="Previews" testid="card-previews">
		{#snippet actions()}{@render refresh()}{/snippet}
		{#if settings?.configured && !settings.enabled}
			<p><span aria-hidden="true">○</span> Previews are off: nothing new is built. Open ones run until their pull request is closed or they reach their age.</p>
		{/if}
		{#if settings?.waiting_full}<p class="warn">20 previews wait, so newer pull requests are left out.</p>{/if}
		{#if previews.length === 0}
			<div data-testid="previews-empty">
				<p>A preview is a copy of this project made for one pull request, at an address of its own. It is removed when the pull request is closed.</p>
				{#if !isAdmin()}
					<p class="hint">No preview yet. An administrator sets previews up.</p>
				{:else if !settings?.configured && !settingUp}
					<div class="actions"><button type="button" class="primary" onclick={async () => {
						settingUp = true;
						// The button is gone: the focus goes to the form it opened.
						await tick();
						document.getElementById('c-pv-settings-title')?.focus();
					}}>Set up previews</button></div>
				{:else}
					<p class="hint">No preview yet.{settings?.enabled === false ? '' : ' One appears when a pull request is opened or gets a new commit.'}</p>
				{/if}
			</div>
		{:else}
			<ul class="list" role="list" aria-label="Previews, open ones first">
				{#each previews as p (p.number)}
					{const link = $derived(pullLink(settings, p.number))}
					{const s = $derived(previewState(p.state))}
					{const own = $derived(services.filter((x) => x.project === p.preview))}
					<li>
						<div class="what">
							<h3>
								<!-- The branch is a stranger's words: it is set apart, and a screen reader hears whose they are. -->
								{#if link}<a class="num" href={link} target="_blank" rel="noopener noreferrer"><span class="sr">Pull request </span>#{p.number}<span class="sr"> (opens another site)</span></a>{:else}<span class="num"><span class="sr">Pull request </span>#{p.number}</span>{/if}
								<span class="brk" title="Branch, named by the author"><span class="sr">Branch, named by the author: </span><bdi>{p.branch}</bdi></span>
								<Badge symbol={s.symbol} icon={s.icon} word={s.word} />
							</h3>
							{#each p.addresses as a (a)}
								{const done = $derived(copied?.address === a && copied.ok)}
								<p class="address">
									<a class="brk" href="https://{a}" target="_blank" rel="noopener noreferrer">{a}<span class="sr"> (opens the preview in a new tab)</span></a>
									<button type="button" class="copy" title={done ? 'Copied' : 'Copy the address'} onclick={() => void copy(a)}>{#if done}<StatusIcon name="ok" />{:else}<Icon name="copy" />{/if}<span class="sr">Copy {a}</span></button>
								</p>
								{#if copied?.address === a && !copied.ok}<p aria-hidden="true"><StatusIcon name="warn" /> Not copied. Select the address and copy it yourself.</p>{/if}
							{/each}
							{#each previewNotes(p, settings?.enabled !== false) as note (note)}<p class="brk">{note}</p>{/each}
							{#if p.reason}<p class="brk">Reason, which may quote the author: <bdi>{p.reason}</bdi></p>{/if}
							{#if p.state === 'failed' && said[p.number]}<p class="brk">The build's last words, which may quote the author: <bdi>{said[p.number]}</bdi></p>{/if}
							{#if p.login_pending && p.addresses.length && !p.behind_login}<p><StatusIcon name="warn" /> A changed login has not reached the proxy yet. Until then the old login applies. If there was none, anyone with the address can open the app.</p>{/if}
							<ul class="facts" role="list">
								{#if p.addresses.length && p.behind_login}<li>Behind a login</li>{:else if p.addresses.length && !p.login_pending}<li><strong>Open to everyone who knows the address</strong></li>{/if}
								{#if p.fork}<li>From a fork or a bot</li>{/if}
								<li>Commit <code>{p.commit.slice(0, 7)}</code></li>
								{#each ageFacts(p, now) as fact (fact)}<li title={fact.startsWith('Made') ? absolute(p.created_at) : undefined}>{fact}</li>{/each}
								{#if own.length}<li>{#each own as x, i (x.service)}{i ? ', ' : ''}<a href={servicePath(x)}>{x.name}<span class="sr">{' '}of {name(p)}</span></a>{/each}</li>{/if}
							</ul>
						</div>
						<div class="actions">
							{#if p.state === 'active' && p.addresses.length === 1}
								<a class="button line-button" href="https://{p.addresses[0]}" target="_blank" rel="noopener noreferrer"><Icon name="external" /> Open preview<span class="sr"> of {name(p)} (opens in a new tab)</span></a>
							{:else if p.state === 'active' && p.addresses.length > 1}
								<MenuButton label="Open preview" about="of {name(p)}" icon="external" items={p.addresses.map((a) => ({ label: a, href: `https://${a}`, external: true }))} />
							{/if}
							{#if p.needs_approval && can('previews.approve') && isAdmin()}<button type="button" class="primary line-button" onclick={() => void approve(p)}>Approve<span class="sr"> {name(p)}</span></button>{/if}
							{#if can('previews.rebuild') && canRebuild(p)}<button type="button" class="line-button" onclick={() => void rebuild(p)}>Rebuild<span class="sr"> {name(p)}</span></button>{/if}
							{#if isAdmin() && p.state !== 'closed'}<button type="button" class="line-button" onclick={() => void remove(p)}>Remove<span class="sr"> {name(p)}</span></button>{/if}
						</div>
						{#if rebuilt?.number === p.number}<p class="brk under" aria-hidden="true" data-testid="rebuilt">{#if rebuilt.refused}<StatusIcon name="warn" />{' '}{/if}{rebuilt.text}</p>{/if}
						{#if composed && isOpen(p)}
							<div class="under"><ComposeChanges {project} number={p.number} commit={p.commit} since="{p.state} {p.approved_commit ?? ''} {p.applied_commit ?? ''}" label="What changes in the Compose file: {name(p)}" /></div>
						{/if}
					</li>
				{/each}
			</ul>
			<p class="hint">A push to production can wait for one running preview build or deploy. A service added to the project after a preview was made does not reach that preview, also not with Rebuild: remove the preview, then press Rebuild when it says Closed. A fork's commit then needs its approval again.</p>
			{#if isAdmin() && settings && !settings.enabled && open.length}
				<div class="actions"><button type="button" onclick={removeAll}>Remove all previews</button></div>
			{/if}
		{/if}
	</Card></div>

	{#if isAdmin() && settings && (settings.configured || settingUp)}
		<div class="stack">
			<PreviewSettingsForm
				{settings}
				{say}
				{failure}
				saved={async () => {
					await load(false);
				}}
			/>
		</div>
	{/if}
{/if}

<style>
	.list,
	.facts {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.list > li {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		align-items: start;
		gap: 0.5rem 1.5rem;
		padding: 1.125rem 0;
		border-bottom: 1px solid var(--line);
	}
	.list > li:first-child {
		padding-top: 0;
	}
	.what p {
		margin: 0.375rem 0 0;
	}
	h3 {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.625rem;
		min-height: var(--target);
		margin: 0;
		font-size: 1rem;
		font-weight: 600;
	}
	.num {
		color: var(--muted);
		font-weight: 500;
	}
	.what .address {
		display: flex;
		align-items: center;
		gap: 0.25rem;
		margin: 0;
	}
	.copy {
		flex: none;
		display: grid;
		place-items: center;
		width: var(--target);
		min-width: var(--target);
		padding: 0;
		border: 0;
		background: none;
		color: var(--muted);
	}
	.copy:hover {
		background: var(--surface-2);
		color: var(--text);
	}
	.facts {
		display: flex;
		flex-wrap: wrap;
		gap: 0.25rem 1.25rem;
		margin-top: 0.375rem;
		color: var(--muted);
		font-size: 0.875rem;
		overflow-wrap: anywhere;
	}
	.facts strong {
		color: var(--text);
	}
	.list .actions {
		justify-content: flex-end;
		gap: 0.5rem;
		margin: 0;
	}
	.list .button {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
	}
	.under {
		grid-column: 1 / -1;
		margin: 0;
	}
	@media (max-width: 56.24rem) {
		.list > li {
			grid-template-columns: minmax(0, 1fr);
		}
		.list .actions {
			justify-content: flex-start;
		}
	}
	.list + .hint {
		margin: 1rem 0 0;
	}
	@media (max-width: 56.24rem) {
		.list > li,
		.list > li:first-child {
			gap: 0.75rem;
			padding: 1rem 0;
		}
		.list .actions {
			gap: 0.75rem;
		}
	}
	@media (max-width: 56.24rem) {
		.list .actions:has(> :nth-child(3)) {
			flex-direction: column;
			align-items: stretch;
		}
		.list .actions > :global(*),
		.list .actions :global(.button) {
			justify-content: center;
		}
	}
</style>
