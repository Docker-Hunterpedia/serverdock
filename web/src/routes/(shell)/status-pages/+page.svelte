<script lang="ts">
	// Status pages (plan 0063, D7 to D9): what the public page shows, its domain, publishing, incidents and planned work.
	// The page itself is one HTML file the server writes; the preview is that HTML in a sandboxed frame.
	import { onDestroy, onMount, tick } from 'svelte';
	import { page as here } from '$app/state';
	import Alerts from '../../../lib/Alerts.svelte';
	import Badge from '../../../lib/Badge.svelte';
	import Card from '../../../lib/Card.svelte';
	import ConfirmDialog from '../../../lib/ConfirmDialog.svelte';
	import Dialog from '../../../lib/Dialog.svelte';
	import Field from '../../../lib/Field.svelte';
	import GuideLink from '../../../lib/GuideLink.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import { ApiError, actionCall, runAction, type ActionInput, type ActionName } from '../../../lib/api';
	import { checkDomain, checkFailure } from '../../../lib/domains';
	import { loadErrorMessage, mutationMessage } from '../../../lib/services';
	import { docUrl } from '../../../lib/site';
	import { absolute } from '../../../lib/time';
	import { STAGES, getPage, listPages, newlyPublic, previewPage, stageWord, type Choice, type Page, type Row, type Saved } from '../../../lib/statuspages';

	let pages: Page[] | undefined = $state();
	let choices: Choice[] = $state([]);
	let current: Page | undefined = $state();
	let loadError: string | null = $state(null);
	let actError: string | null = $state(null);
	let status = $state('Loading the status pages…');
	let ctrl: AbortController | undefined;
	let alerts: Alerts | undefined = $state();
	let confirm: ConfirmDialog | undefined = $state();
	let heading: HTMLElement | undefined = $state();

	let form = $state({ title: '', intro: '', zone: 'UTC', domain: '', indexable: false });
	let rows: Row[] = $state([]);
	let formError = $state('');
	let dns = $state('');
	let preview = $state('');
	let busy = $state(false);
	const zones = Intl.supportedValuesOf('timeZone');

	async function load(id: number | undefined = current?.id, said = '') {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const out = await listPages(c.signal);
			const one = id && out.pages?.some((p) => p.id === id) ? await getPage(id, c.signal) : undefined;
			if (c !== ctrl) return;
			pages = out.pages ?? [];
			choices = out.checks ?? [];
			open(one);
			loadError = null;
			status = said;
		} catch (e) {
			if (c !== ctrl) return;
			const msg = await loadErrorMessage(e);
			if (msg !== undefined) {
				loadError = msg;
				status = '';
			}
		}
	}

	/** The form as the page is saved: the checks on the page first, in their order, then the others. */
	function open(p: Page | undefined) {
		current = p;
		formError = dns = preview = '';
		if (!p) return;
		form = { title: p.title, intro: p.intro ?? '', zone: p.zone, domain: p.domain ?? '', indexable: p.indexable };
		const on = (p.checks ?? []).map((c) => ({ check: c.check, on: true, name: c.name, group: c.group ?? '', show_address: !!c.show_address }));
		rows = [...on, ...choices.filter((c) => !on.some((r) => r.check === c.name)).map((c) => ({ check: c.name, on: false, name: c.name, group: '', show_address: false }))];
	}

	async function choose(id: number | undefined) {
		actError = null;
		status = '';
		if (id === undefined) open(undefined);
		else await load(id);
		await tick();
		heading?.focus();
	}

	onMount(async () => {
		await load();
		const check = here.url.searchParams.get('incident');
		if (!check) return;
		const at = pages?.find((p) => p.checks?.some((c) => c.check === check));
		if (!at) {
			actError = `No status page shows “${check}”. Add it to a page to write about it there.`;
			return;
		}
		await choose(at.id);
		writeIncident(undefined, check);
	});
	onDestroy(() => ctrl?.abort());

	const why = (e: unknown) => {
		if (!(e instanceof ApiError)) throw e;
		return mutationMessage(e);
	};

	async function done(out: Saved, said: string) {
		await load(out.id, [said, out.note].filter(Boolean).join(' '));
		alerts?.focusStatus();
	}

	let newDialog: Dialog | undefined = $state();
	let newTitle = $state('');
	let newError = $state('');
	async function create(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		newError = newTitle.trim() ? '' : 'Give the page a title.';
		if (newError) return;
		busy = true;
		try {
			const out = await runAction<Saved>('status_pages.save', { title: newTitle.trim(), zone: Intl.DateTimeFormat().resolvedOptions().timeZone, checks: [] });
			newDialog?.close();
			await done(out, 'Made the page. It is private until you publish it.');
		} catch (err) {
			newError = why(err);
		} finally {
			busy = false;
		}
	}

	const chosen = () => rows.filter((r) => r.on).map((r) => ({ check: r.check, name: r.name.trim(), group: r.group.trim(), show_address: r.show_address }));

	async function save(e: SubmitEvent) {
		e.preventDefault();
		const p = current;
		if (busy || !p) return;
		formError = !form.title.trim() ? 'Give the page a title.' : rows.some((r) => r.on && !r.name.trim()) ? 'Each check that is shown needs a name for visitors.' : '';
		if (formError) return;
		const added = p.published ? newlyPublic(p.checks, rows, choices) : [];
		if (added.length) {
			const ok = await confirm?.ask({ title: 'Make this public?', lines: ['The page is published. Saving shows everybody:', ...added], confirm: 'Save and make public' });
			if (!ok) return;
		}
		busy = true;
		try {
			const out = await runAction<Saved>('status_pages.save', { id: p.id, ...form, title: form.title.trim(), domain: form.domain.trim(), checks: chosen(), ...(added.length ? { public: added } : {}) });
			await done(out, 'Saved.');
		} catch (err) {
			formError = why(err);
		} finally {
			busy = false;
		}
	}

	async function checkDns() {
		if (!current?.domain) return;
		dns = 'Checking…';
		try {
			const r = await checkDomain(current.domain);
			dns = r.message?.heading ? `${r.message.heading}. ${r.message.happened ?? ''}` : 'Checked.';
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			dns = checkFailure(e);
		}
	}

	async function publish() {
		const p = current;
		if (!p || busy) return;
		const ok = await confirm?.ask({
			title: `Publish “${p.title}”?`,
			lines: [
				`Anyone on the internet can read it at ${p.domain || 'its domain'}, without signing in. They see its title and introduction, group names, 90 days of history, your incidents and planned work, and:`,
				...(p.public ?? [])
			],
			confirm: `Publish “${p.title}”`
		});
		if (!ok) return;
		await act('status_pages.publish', { id: p.id, published: true, public: p.public ?? [] }, 'Published.');
	}

	async function unpublish() {
		const p = current;
		if (!p) return;
		const ok = await confirm?.ask({ title: `Unpublish “${p.title}”?`, lines: ['The address answers “not found” at once. Search engines may keep a copy for a while.'], confirm: 'Unpublish' });
		if (ok) await act('status_pages.publish', { id: p.id, published: false }, 'Unpublished. Only people signed in to ServerDock can read it.');
	}

	async function act<N extends ActionName>(name: N, input: ActionInput<N>, said: string) {
		actError = null;
		busy = true;
		try {
			await done(await runAction<Saved>(...actionCall(name, input)), said);
			if (current) await tick().then(() => heading?.focus());
		} catch (err) {
			actError = why(err);
		} finally {
			busy = false;
		}
	}

	async function remove() {
		const p = current;
		if (!p) return;
		const ok = await confirm?.ask({ title: `Remove the status page “${p.title}”?`, lines: ['Its domain, incidents and planned work are removed. The checks stay.'], confirm: `Remove “${p.title}”`, danger: true });
		if (!ok) return;
		actError = null;
		try {
			await runAction('status_pages.remove', { id: p.id, title: p.title }, undefined, p.title);
			current = undefined;
			await load(undefined, `Removed “${p.title}”.`);
			alerts?.focusStatus();
		} catch (err) {
			actError = why(err);
		}
	}

	async function showPreview() {
		if (!current) return;
		try {
			preview = (await previewPage(current.id)).html;
		} catch (e) {
			actError = why(e);
		}
	}

	// Incidents and planned work share the list of the page's checks.
	let incidentDialog: Dialog | undefined = $state();
	let workDialog: Dialog | undefined = $state();
	let incident = $state({ id: 0, title: '', stage: 'investigating', body: '', checks: [] as string[] });
	let work = $state({ title: '', start: '', end: '', checks: [] as string[] });
	let dialogError = $state('');

	function writeIncident(id?: number, check?: string) {
		const i = current?.incidents?.find((x) => x.id === id);
		incident = { id: i?.id ?? 0, title: i?.title ?? '', stage: i?.updates?.at(-1)?.stage ?? 'investigating', body: '', checks: check ? [check] : [] };
		dialogError = '';
		incidentDialog?.open();
	}

	function planWork() {
		work = { title: '', start: '', end: '', checks: [] };
		dialogError = '';
		workDialog?.open();
	}

	async function send<N extends ActionName>(dialog: Dialog | undefined, name: N, input: ActionInput<N>, said: string) {
		if (busy) return;
		busy = true;
		dialogError = '';
		try {
			const out = await runAction<Saved>(...actionCall(name, input));
			dialog?.close();
			await load(current?.id, [said, out.note].filter(Boolean).join(' '));
			alerts?.focusStatus();
		} catch (err) {
			dialogError = why(err);
		} finally {
			busy = false;
		}
	}

	function saveIncident(e: SubmitEvent) {
		e.preventDefault();
		if (!current) return;
		dialogError = !incident.id && !incident.title.trim() ? 'Give the incident a short title.' : !incident.body.trim() ? 'Write what visitors should know.' : '';
		if (dialogError) return;
		if (incident.id) void send(incidentDialog, 'status_pages.incident_update', { id: incident.id, stage: incident.stage, body: incident.body }, 'Added the message.');
		else void send(incidentDialog, 'status_pages.incident_add', { page: current.id, title: incident.title, stage: incident.stage, body: incident.body, checks: incident.checks }, 'Wrote the incident.');
	}

	function saveWork(e: SubmitEvent) {
		e.preventDefault();
		if (!current) return;
		dialogError = !work.title.trim() ? 'Give the work a short title.' : !work.start || !work.end ? 'Choose when it starts and ends.' : !work.checks.length ? 'Choose the checks the work touches.' : '';
		if (dialogError) return;
		// The fields are in this browser's time; the server takes it with its offset.
		void send(workDialog, 'status_pages.maintenance_add', { page: current.id, title: work.title, start: new Date(work.start).toISOString(), end: new Date(work.end).toISOString(), checks: work.checks }, 'Planned the work.');
	}

	async function drop(what: 'incident' | 'maintenance', id: number, title: string) {
		const ok = await confirm?.ask({ title: `Remove “${title}”?`, lines: ['It is taken off the page.'], confirm: 'Remove', danger: true });
		if (ok) await act(`status_pages.${what}_remove`, { id }, `Removed “${title}”.`);
	}
</script>

<svelte:head>
	<title>Status pages · ServerDock</title>
</svelte:head>

<div class="head">
	<div>
		<p class="eyebrow">Infrastructure</p>
		<PageHeading>Status pages</PageHeading>
		<p class="sub">A page for your visitors that says what works, made from your uptime checks.</p>
	</div>
	<div class="actions">
		<GuideLink href={docUrl('guides/status-page/')} about="status pages" />
		{#if !current}<button type="button" class="primary" onclick={() => ((newTitle = newError = ''), newDialog?.open())}>New status page…</button>{/if}
	</div>
</div>

<Alerts error={actError ?? (loadError ? `Could not load the status pages. ${loadError}` : null)} {status} bind:this={alerts} />

{#if loadError}
	<p><button type="button" onclick={() => load()}>Try again</button></p>
{:else if pages === undefined}
	<p class="note">Loading the status pages…</p>
{:else if !current}
	<Card id="pages" title="Your status pages" landmark={false}>
		{#if pages.length}
			<ul class="list" role="list">
				{#each pages as p (p.id)}
					<li>
						<span><button type="button" class="link name" onclick={() => choose(p.id)}>{p.title}</button><span class="small">{p.domain || 'No domain'} · {p.checks?.length ?? 0} {p.checks?.length === 1 ? 'check' : 'checks'} shown</span></span>
						{#if p.published}<Badge icon="ok" word="Published" />{:else}<Badge symbol="○" word="Private" tone="dashed" />{/if}
					</li>
				{/each}
			</ul>
		{:else}
			<p class="note">No status page yet.{#if !choices.length}{' '}First <a href="/uptime">add an uptime check</a>: a page shows checks.{/if}</p>
		{/if}
	</Card>
{:else}
	{const p = $derived(current)}
	<p><button type="button" class="link" onclick={() => choose(undefined)}>All status pages</button></p>
	<div class="head">
		<div>
			<h2 bind:this={heading} tabindex="-1">{p.title}</h2>
			<p>
				{#if p.published}<Badge icon="ok" word="Published" /> Anyone can read it at <a href="https://{p.domain}" rel="noreferrer" target="_blank">{p.domain}</a>.
				{:else}<Badge symbol="○" word="Private" tone="dashed" /> Only people signed in to ServerDock can read it.{/if}
			</p>
		</div>
		<div class="actions">
			{#if p.published}<button type="button" onclick={unpublish}>Unpublish</button>
			{:else}<button type="button" class="primary" onclick={publish}>Publish…</button>{/if}
			<button type="button" onclick={showPreview}>Preview</button>
		</div>
	</div>

	{#if preview}
		<Card id="preview" title="Preview" landmark={false}>
			{#snippet actions()}<button type="button" onclick={() => (preview = '')}>Close the preview</button>{/snippet}
			<iframe sandbox="" srcdoc={preview} title="Preview of the status page"></iframe>
		</Card>
	{/if}

	<form onsubmit={save} novalidate>
		<Card id="about" title="Title and address" landmark={false}>
			<Field id="s-title" label="Title" bind:value={form.title} maxlength={100} />
			<div class="field">
				<label for="s-intro">Introduction (optional)</label>
				<textarea id="s-intro" rows="2" maxlength="500" bind:value={form.intro}></textarea>
			</div>
			<Field id="s-zone" label="Time zone of the page" bind:value={form.zone} list="zones" />
			<datalist id="zones">{#each zones as z (z)}<option value={z}></option>{/each}</datalist>
			<Field id="s-domain" label="Own domain" bind:value={form.domain} hint={p.published ? 'Unpublish the page to change it.' : 'For example status.example.com. Point its DNS record at this server, save, then check DNS.'} readonly={p.published} />
			{#if p.domain && form.domain.trim() === p.domain}
				<button type="button" onclick={checkDns}>Check DNS</button>
			{/if}
			<p role="status" class="said">{dns}</p>
			<label class="chk"><input type="checkbox" bind:checked={form.indexable} /> <span>May be found by search engines</span></label>
		</Card>

		<Card id="shown" title="What the page shows" landmark={false}>
			{#if rows.length}
				<p class="note">Visitors see the name you give here, never the check’s own name. Checks in the same group are listed together.</p>
				{#each rows as r, i (r.check)}
					<fieldset>
						<legend>{r.check}</legend>
						<label class="chk"><input type="checkbox" bind:checked={r.on} /> <span>Show <span class="sr">{r.check} </span>on the page</span></label>
						{#if r.on}
							<Field id="n{i}" label="Name visitors read" bind:value={r.name} maxlength={60} />
							<Field id="g{i}" label="Group (optional)" bind:value={r.group} maxlength={60} />
							{const address = $derived(choices.find((c) => c.name === r.check)?.address)}
							{#if address}<label class="chk"><input type="checkbox" bind:checked={r.show_address} /> <span>Also show its address, <span class="brk">{address}</span></span></label>{/if}
						{/if}
					</fieldset>
				{/each}
			{:else}
				<p class="note">There are no uptime checks. <a href="/uptime">Add a check</a>.</p>
			{/if}
		</Card>
		{#if formError}<p class="error" role="alert">{formError}</p>{/if}
		<div class="actions"><button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Save the page</button></div>
	</form>

	<Card id="incidents" title="Incidents" landmark={false}>
		{#snippet actions()}<button type="button" onclick={() => writeIncident()}>Write an incident…</button>{/snippet}
		{#if p.incidents?.length}
			<ul class="list" role="list">
				{#each [...p.incidents].reverse() as i (i.id)}
					{const last = $derived(i.updates?.at(-1))}
					<li>
						<span><b>{i.title}</b><span class="small">{stageWord(last?.stage ?? '')}{last ? `, ${absolute(last.at)}` : ''}</span><span class="small brk">{last?.body}</span></span>
						<span class="actions">
							<button type="button" onclick={() => writeIncident(i.id)}>Add a message<span class="sr"> to {i.title}</span></button>
							<button type="button" onclick={() => drop('incident', i.id, i.title)}>Remove<span class="sr"> {i.title}</span></button>
						</span>
					</li>
				{/each}
			</ul>
		{:else}
			<p class="note">None. ServerDock never publishes an outage by itself: the bars show it, and you write what to say.</p>
		{/if}
	</Card>

	<Card id="work" title="Planned work" landmark={false}>
		{#snippet actions()}<button type="button" onclick={planWork}>Plan work…</button>{/snippet}
		{#if p.maintenance?.length}
			<ul class="list" role="list">
				{#each p.maintenance as m (m.id)}
					<li>
						<span><b>{m.title}</b><span class="small">{absolute(m.start)} to {absolute(m.end)}</span><span class="small">{(m.checks ?? []).join(', ')}</span></span>
						<button type="button" onclick={() => drop('maintenance', m.id, m.title)}>Remove<span class="sr"> {m.title}</span></button>
					</li>
				{/each}
			</ul>
		{:else}
			<p class="note">None planned. It is shown on the page 7 days before, and no alert is sent for its checks while it runs.</p>
		{/if}
	</Card>

	<div class="actions"><button type="button" class="danger" onclick={remove}>Remove the page…</button></div>
{/if}

<ConfirmDialog bind:this={confirm} />

<Dialog bind:this={newDialog} title="New status page">
	<form onsubmit={create} novalidate>
		<Field id="new-title" label="Title" bind:value={newTitle} error={newError} maxlength={100} />
		<div class="actions end">
			<button type="button" onclick={() => newDialog?.close()}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Make the page</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={incidentDialog} title={incident.id ? 'Add a message' : 'Write an incident'}>
	<form onsubmit={saveIncident} novalidate>
		{#if incident.id}
			<p><b>{incident.title}</b></p>
		{:else}
			<Field id="i-title" label="Title" bind:value={incident.title} maxlength={120} />
			<fieldset>
				<legend>What it touches (optional)</legend>
				{#each current?.checks ?? [] as c (c.check)}
					<label class="chk"><input type="checkbox" value={c.check} bind:group={incident.checks} /> <span>{c.name}</span></label>
				{/each}
			</fieldset>
		{/if}
		<div class="field">
			<label for="i-stage">Stage</label>
			<select id="i-stage" bind:value={incident.stage}>{#each STAGES as [v, w] (v)}<option value={v}>{w}</option>{/each}</select>
		</div>
		<div class="field">
			<label for="i-body">Message for visitors</label>
			<textarea id="i-body" rows="4" maxlength="2000" bind:value={incident.body}></textarea>
		</div>
		{#if dialogError}<p class="error" role="alert">{dialogError}</p>{/if}
		<div class="actions end">
			<button type="button" onclick={() => incidentDialog?.close()}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>{current?.published ? 'Publish the message' : 'Save the message'}</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={workDialog} title="Plan work">
	<form onsubmit={saveWork} novalidate>
		<Field id="w-title" label="Title" bind:value={work.title} maxlength={120} />
		<div class="field">
			<label for="w-start">Starts (your time)</label>
			<input id="w-start" type="datetime-local" bind:value={work.start} />
		</div>
		<div class="field">
			<label for="w-end">Ends (your time)</label>
			<input id="w-end" type="datetime-local" bind:value={work.end} />
		</div>
		<fieldset>
			<legend>What it touches</legend>
			{#each current?.checks ?? [] as c (c.check)}
				<label class="chk"><input type="checkbox" value={c.check} bind:group={work.checks} /> <span>{c.name}</span></label>
			{/each}
		</fieldset>
		{#if dialogError}<p class="error" role="alert">{dialogError}</p>{/if}
		<div class="actions end">
			<button type="button" onclick={() => workDialog?.close()}>Cancel</button>
			<button type="submit" class="primary" aria-disabled={busy ? 'true' : undefined}>Plan the work</button>
		</div>
	</form>
</Dialog>

<style>
	form,
	.head ~ :global([role='group']) {
		margin-bottom: 1.125rem;
	}
	form > :global([role='group']) {
		margin-bottom: 1.125rem;
	}
	ul.list {
		margin: 0;
		padding: 0;
	}
	ul.list li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	ul.list li:last-child {
		border-bottom: 0;
	}
	button.name {
		display: block;
		padding-inline: 0;
		font-weight: 600;
		text-align: left;
	}
	.small {
		display: block;
	}
	fieldset {
		margin: 0 0 0.75rem;
		min-width: 0;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
	}
	legend {
		overflow-wrap: anywhere;
	}
	textarea {
		width: 100%;
	}
	iframe {
		width: 100%;
		height: 32rem;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
	}
</style>
