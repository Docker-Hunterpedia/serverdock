<script lang="ts">
	// PREVIEW (phase 3, D3): the status pages and their editor. The public page is /preview-status.
	import { tick } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import { preview } from '../../../../../lib/preview/flags.svelte';
	import { STAGES, status, type Incident, type Stage, type StatusPage } from '../../../../../lib/preview/fleet/status.svelte';
	import { uptime } from '../../../../../lib/preview/fleet/uptime.svelte';

	let id = $state('');
	const current = $derived(status.pages.find((p) => p.id === id));
	const check = (cid: string) => uptime.checks.find((c) => c.id === cid);
	const shown = (p: StatusPage) => p.groups.flatMap((g) => g.items).filter((i) => i.show).length;
	let risk: RiskDialog | undefined = $state();
	let heading: HTMLElement | undefined = $state();
	let listHeading: HTMLElement | undefined = $state();

	async function choose(to: string) {
		id = to;
		await tick();
		(to ? heading : listHeading)?.focus();
	}
	function newPage() {
		const n = `page${status.pages.length + 1}`;
		status.pages.push({ id: n, title: 'New status page', domain: '', dns: 'unchecked', published: false, groups: [{ name: 'Services', items: uptime.checks.map((c) => ({ check: c.id, label: c.name, show: false, address: false })) }], incidents: [], maintenance: [] });
		void choose(n);
	}
	function checkDns(p: StatusPage) {
		p.dns = preview.fail ? 'wrong' : 'ok';
	}
	async function publish(p: StatusPage) {
		const ok = await risk?.ask({
			title: `Publish “${p.title}”?`,
			happens: `Anyone on the internet who knows or finds ${p.domain && p.dns === 'ok' ? p.domain : 'its address'} can read it, without signing in.`,
			keeps: `They see the page title, group names, ${shown(p)} checks with the names you gave them, their history, and your incident and maintenance notes. Addresses only where you ticked them.`,
			code: false,
			confirm: `Publish “${p.title}”`
		});
		if (ok) setPublished(p, true);
	}

	/** The button pressed is replaced by the other one, so focus goes to the page's name. */
	async function setPublished(p: StatusPage, to: boolean) {
		p.published = to;
		await tick();
		heading?.focus();
	}

	let incident: Dialog | undefined = $state();
	let editing: Incident | undefined = $state();
	let title = $state('');
	let stage = $state<Stage>('Investigating');
	let text = $state('');
	let error = $state('');
	function write(i?: Incident, to?: Stage) {
		editing = i;
		title = i?.title ?? '';
		stage = to ?? i?.notes[0].stage ?? 'Investigating';
		text = error = '';
		incident?.open();
	}
	function saveIncident(e: SubmitEvent) {
		e.preventDefault();
		if (!current) return;
		error = !title.trim() ? 'Give the incident a short title.' : !text.trim() ? 'Write what visitors should know.' : '';
		if (error) return;
		const note = { when: 'Just now', stage, text: text.trim() };
		if (editing) editing.notes.unshift(note);
		else current.incidents.unshift({ id: Date.now(), title: title.trim(), notes: [note] });
		incident?.close();
	}

	let maint: Dialog | undefined = $state();
	let mTitle = $state('');
	let mDate = $state('');
	let mFrom = $state('02:00');
	let mTo = $state('03:00');
	let mText = $state('');
	function planMaintenance() {
		mTitle = mText = error = '';
		mDate = '';
		maint?.open();
	}
	function saveMaintenance(e: SubmitEvent) {
		e.preventDefault();
		if (!current) return;
		error = !mTitle.trim() ? 'Give the work a short title.' : !mDate ? 'Choose a date.' : '';
		if (error) return;
		current.maintenance.push({ id: Date.now(), title: mTitle.trim(), when: `${mDate}, ${mFrom} to ${mTo} (Europe/Berlin)`, text: mText.trim() });
		maint?.close();
	}
</script>

{#if !current}
	<Card id="pages" title="Your status pages" landmark={false}>
		{#snippet actions()}<button type="button" class="primary" onclick={newPage}>New status page</button>{/snippet}
		<h3 class="sr" bind:this={listHeading} tabindex="-1">All status pages</h3>
		<ul class="list" role="list">
			{#each status.pages as p (p.id)}
				<li>
					<span><button type="button" class="link name" onclick={() => choose(p.id)}>{p.title}</button><span class="small">{p.domain || 'No domain'} · {shown(p)} {shown(p) === 1 ? 'check' : 'checks'} shown</span></span>
					{#if p.published}<Badge icon="ok" word="Published" />{:else}<Badge symbol="○" word="Private" tone="dashed" />{/if}
				</li>
			{/each}
		</ul>
	</Card>
{:else}
	<p class="back"><button type="button" class="link" onclick={() => choose('')}>All status pages</button></p>
	<div class="bar">
		<div>
			<h2 bind:this={heading} tabindex="-1">{current.title}</h2>
			<p>
				{#if current.published}<Badge icon="ok" word="Published" /> Anyone can read it. Changes show at once.
				{:else}<Badge symbol="○" word="Private" tone="dashed" /> Only people signed in to ServerDock can read it.{/if}
			</p>
		</div>
		<div class="btns">
			{#if current.published}<button type="button" onclick={() => setPublished(current, false)}>Make private</button>
			{:else}<button type="button" class="primary" onclick={() => publish(current)}>Publish…</button>{/if}
			<a class="button" href="/preview-status?page={current.id}">View the page</a>
		</div>
	</div>

	<div class="duo">
		<Card id="about" title="Title and address" landmark={false}>
			<Field id="s-title" label="Title" bind:value={current.title} />
			<div class="field">
				<label for="s-domain">Own domain (optional)</label>
				<input id="s-domain" value={current.domain} spellcheck="false" autocapitalize="none" oninput={(e) => ((current.domain = e.currentTarget.value), (current.dns = 'unchecked'))} />
				<p class="hint">For example status.example.com</p>
			</div>
			<button type="button" onclick={() => checkDns(current)} disabled={!current.domain.trim()}>Check DNS</button>
			<div role="status">
				{#if current.dns === 'ok'}<p class="res"><StatusIcon name="ok" /> <span><code>{current.domain}</code> points to this server.</span></p>
				{:else if current.dns === 'wrong'}<p class="res"><StatusIcon name="error" /> <span><code>{current.domain}</code> points to <code>198.51.100.7</code>, not to this server. At your DNS provider, set its A record to <code>203.0.113.10</code>, then check again.</span></p>
				{:else if current.domain}<p class="small">Not checked yet.</p>{/if}
			</div>
		</Card>

		<Card id="groups" title="What the page shows" landmark={false}>
			{#each current.groups as g, gi (gi)}
				<fieldset>
					<legend>Group</legend>
					<Field id="g{gi}" label="Group name" bind:value={g.name} />
					{#each g.items as item (item.check)}
						<div class="item">
							<label class="chk"><input type="checkbox" bind:checked={item.show} /> <span>Show <b>{check(item.check)?.name ?? item.check}</b></span></label>
							{#if item.show}
								<div class="sub-item">
									<Field id="n{gi}-{item.check}" label="Name visitors see" bind:value={item.label} />
									<label class="chk"><input type="checkbox" bind:checked={item.address} /> <span>Also show its address</span></label>
									{#if item.address}<p class="hint brk">Visitors will see {check(item.check)?.address}</p>{/if}
								</div>
							{/if}
						</div>
					{/each}
				</fieldset>
			{/each}
			<button type="button" onclick={() => current.groups.push({ name: 'New group', items: uptime.checks.map((c) => ({ check: c.id, label: c.name, show: false, address: false })) })}>Add group</button>
		</Card>
	</div>

	<div class="duo">
		<Card id="incidents" title="Incidents" landmark={false}>
			{#snippet actions()}<button type="button" onclick={() => write()}>Write incident</button>{/snippet}
			{#each current.incidents as i (i.id)}
				{@const last = i.notes[0]}
				<div class="entry">
					<p><StatusIcon name={last.stage === 'Resolved' ? 'ok' : 'warn'} /> <b>{i.title}</b> <span class="st">{last.stage}</span></p>
					<p class="small">{last.when}: {last.text}</p>
					{#if last.stage !== 'Resolved'}
						<div class="btns">
							<button type="button" onclick={() => write(i)}>Add update<span class="sr"> to {i.title}</span></button>
							<button type="button" onclick={() => write(i, 'Resolved')}>Resolve<span class="sr"> {i.title}</span></button>
						</div>
					{/if}
				</div>
			{:else}
				<p class="note">No incident written.</p>
			{/each}
		</Card>

		<Card id="maint" title="Planned maintenance" landmark={false}>
			{#snippet actions()}<button type="button" onclick={planMaintenance}>Plan maintenance</button>{/snippet}
			{#each current.maintenance as m (m.id)}
				<div class="entry">
					<p><StatusIcon name="info" /> <b>{m.title}</b></p>
					<p class="small">{m.when}{m.text ? `. ${m.text}` : ''}</p>
					<button type="button" onclick={() => (current.maintenance = current.maintenance.filter((x) => x !== m))}>Remove<span class="sr"> {m.title}</span></button>
				</div>
			{:else}
				<p class="note">Nothing planned.</p>
			{/each}
		</Card>
	</div>
{/if}

<RiskDialog bind:this={risk} />

<Dialog bind:this={incident} title={editing ? (stage === 'Resolved' ? 'Resolve incident' : 'Add an update') : 'Write an incident'}>
	<form onsubmit={saveIncident} novalidate>
		{#if !editing}<Field id="i-title" label="Title" bind:value={title} />{/if}
		<div class="field"><label for="i-stage">State</label><select id="i-stage" bind:value={stage}>{#each STAGES as s (s)}<option>{s}</option>{/each}</select></div>
		<div class="field">
			<label for="i-text">Message</label>
			<textarea id="i-text" rows="4" bind:value={text} aria-describedby="i-hint"></textarea>
			<p class="hint" id="i-hint">{current?.published ? 'Everyone sees this at once.' : 'The page is private now.'} Do not name servers or people.</p>
		</div>
		{#if error}<p class="error" role="alert">{error}</p>{/if}
		<div class="actions end">
			<button type="button" onclick={() => incident?.close()}>Cancel</button>
			<button type="submit" class="primary">{stage === 'Resolved' && editing ? 'Resolve incident' : 'Post'}</button>
		</div>
	</form>
</Dialog>

<Dialog bind:this={maint} title="Plan maintenance">
	<form onsubmit={saveMaintenance} novalidate>
		<Field id="m-title" label="Title" bind:value={mTitle} />
		<Field id="m-date" label="Date" type="date" bind:value={mDate} />
		<div class="two">
			<Field id="m-from" label="From" type="time" bind:value={mFrom} />
			<Field id="m-to" label="To (Europe/Berlin)" type="time" bind:value={mTo} />
		</div>
		<Field id="m-text" label="Message (optional)" bind:value={mText} />
		{#if error}<p class="error" role="alert">{error}</p>{/if}
		<div class="actions end">
			<button type="button" onclick={() => maint?.close()}>Cancel</button>
			<button type="submit" class="primary">Plan it</button>
		</div>
	</form>
</Dialog>

<style>
	.list {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.list li {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.list li:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	button.name {
		display: block;
		padding-inline: 0;
		font-weight: 600;
		text-align: left;
	}
	.back {
		margin: -0.5rem 0 0.5rem;
	}
	.back button {
		padding-inline: 0;
	}
	.bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
	}
	.bar h2,
	.bar p {
		margin: 0;
	}
	.bar p {
		margin-top: 0.25rem;
		color: var(--muted);
	}
	.btns {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.res {
		display: flex;
		gap: 0.5rem;
		margin: 0.75rem 0 0;
	}
	.item {
		padding: 0.25rem 0;
	}
	.item > .chk {
		display: flex;
	}
	.sub-item {
		margin-left: 1.75rem;
	}
	.entry {
		padding: 0.75rem 0;
		border-bottom: 1px solid var(--line);
	}
	.entry:first-child {
		padding-top: 0;
	}
	.entry:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	.entry p {
		margin: 0 0 0.375rem;
	}
	.st {
		margin-left: 0.5rem;
		color: var(--muted);
		font-size: 0.8125rem;
	}
	.two {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 0 0.75rem;
	}
	.end {
		justify-content: flex-end;
	}
</style>
