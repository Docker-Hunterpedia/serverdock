<script lang="ts">
	import { goto } from '$app/navigation';
	import Card from '../../../../../lib/Card.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import PIcon from '../../../../../lib/preview/project/PIcon.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { APPS, OUTSIDE, PROJECTS, SERVICES, gb, plural, type App } from '../../../../../lib/preview/import/data';
	import Head from '../../../../../lib/preview/import/Head.svelte';
	import Verdict from '../../../../../lib/preview/import/Verdict.svelte';
	import { answerAll, answered, chosenApps, chosenGroups, move, needs, product, save, type Need } from '../../../../../lib/preview/import/move.svelte';

	const service = (id: string) => SERVICES.find((s) => s.id === id)!;
	const appsIn = (p: string) => APPS.filter((a) => (a.services[0].split('/')[0]) === p);
	const together = (a: App) => APPS.filter((x) => x.group === a.group);

	/** Apps that share data are ticked together. */
	function tick(a: App, on: boolean) {
		for (const x of together(a)) move.chosen[x.id] = on;
		save();
	}
	function tickProject(p: string, on: boolean) {
		for (const a of appsIn(p)) move.chosen[a.id] = on;
		save();
	}
	const some = (p: string) => appsIn(p).some((a) => move.chosen[a.id]);

	const list = $derived(needs());
	const open = $derived(list.filter((n) => !answered(n)));
	const data = $derived(+chosenGroups().reduce((n, g) => n + g.gb, 0).toFixed(1));

	function shift(id: string, by: number) {
		const shown = chosenGroups().map((g) => g.id);
		const other = shown[shown.indexOf(id) + by];
		if (!other) return;
		const i = move.order.indexOf(id);
		const j = move.order.indexOf(other);
		[move.order[i], move.order[j]] = [move.order[j], move.order[i]];
		save();
	}
	const TITLE: Record<Need, string> = {
		git: 'Connect your Git account',
		payment: 'A variable has no value',
		worker: 'shop/worker needs a way to be built',
		strip: 'One rule of tools/files does not move',
		registry: 'crm/app has a private image'
	};
	let message = $state('');
	function next() {
		if (!chosenApps().length) return void (message = 'Tick at least one app.');
		if (open.length) {
			message = `${plural(open.length, 'thing')} still ${open.length === 1 ? 'needs' : 'need'} you.`;
			document.getElementById(`need-${open[0]}`)?.scrollIntoView({ block: 'center' });
			return;
		}
		save();
		void goto('/preview/import/copy');
	}
</script>

<svelte:head><title>Choose what to move · ServerDock</title></svelte:head>

<Head step={2} title="Choose what to move" sub="Tick what comes to ServerDock. The rest stays in {product()} and is not touched.">
	{#snippet actions()}
		<button type="button" class="primary" aria-disabled={open.length || !chosenApps().length ? 'true' : undefined} onclick={next}>Continue to copy and test</button>
	{/snippet}
	{#snippet links()}<button type="button" class="link" onclick={answerAll}>Fill in example answers</button>{/snippet}
</Head>

<p class="status" role="status">{message && (open.length || !chosenApps().length) ? message : ''}</p>

<div class="cols">
	<div class="col">
		<Card id="pick" title="Projects and services">
			{#each PROJECTS.filter((p) => appsIn(p).length) as p (p)}
				<fieldset>
					<legend class="sr">Project {p}</legend>
					<label class="project">
						<input type="checkbox" checked={appsIn(p).every((a) => move.chosen[a.id])} indeterminate={some(p) && !appsIn(p).every((a) => move.chosen[a.id])} onchange={(e) => tickProject(p, e.currentTarget.checked)} />
						<b>{p}</b>
					</label>
					<ul role="list">
						{#each appsIn(p) as a (a.id)}
							{#if a.services.length > 1}
								<li>
									<label><input type="checkbox" checked={move.chosen[a.id]} onchange={(e) => tick(a, e.currentTarget.checked)} /> <span class="nm">Compose stack<small>{a.services.map((id) => service(id).name).join(', ')}: they move together</small></span></label>
									<Verdict verdict="auto" />
								</li>
							{:else}
								<li>
									<label><input type="checkbox" checked={move.chosen[a.id]} onchange={(e) => tick(a, e.currentTarget.checked)} /> <span class="nm">{service(a.id).name}{#if !a.running}<small>Stopped, stays stopped</small>{/if}</span></label>
									<Verdict verdict={service(a.id).verdict} />
								</li>
							{/if}
						{/each}
						{#each SERVICES.filter((s) => s.project === p && s.kind === 'database' && p !== 'blog') as db (db.id)}
							<li>
								<label><input type="checkbox" disabled checked={some(p)} /> <span class="nm">{db.name}<small>{db.id === 'crm/db' ? 'MariaDB, moves as an app: no table browser' : 'Goes with the apps that use it'}</small></span></label>
								<Verdict verdict={db.verdict} />
							</li>
						{/each}
					</ul>
				</fieldset>
			{/each}
			<fieldset class="out" aria-describedby="out-why">
				<legend>monitor</legend>
				<div class="row"><span class="nm">{OUTSIDE.id.split('/')[1]}<small id="out-why">It needs full rights on the server, so it cannot be ticked.</small></span> <Verdict verdict="outside" /></div>
				{#if move.where === 'here'}
					<label><input type="radio" name="outside" value="serve" bind:group={move.outside} onchange={save} /> <span>Keep it running, ServerDock serves {OUTSIDE.domain}</span></label>
					<label><input type="radio" name="outside" value="stop" bind:group={move.outside} onchange={save} /> <span>Its domain may stop</span></label>
				{:else}
					<p class="small">It stays on the old server, and {OUTSIDE.domain} keeps pointing there. Turning that server off stops it.</p>
				{/if}
			</fieldset>
		</Card>
	</div>

	<div class="col">
		<Card id="needs" title="What still needs you">
			{#if !list.length}
				<p>Nothing. Everything you ticked moves by itself.</p>
			{:else}
				<p class="count" role="status">{open.length ? `${open.length} of ${list.length} left` : 'All done'}</p>
				<ul class="needs" role="list">
					{#each list as n (n)}
						<li id="need-{n}">
							<p class="t"><StatusIcon name={answered(n) ? 'ok' : 'warn'} /> <b>{TITLE[n]}</b><span class="small">{answered(n) ? 'Done' : 'To do'}</span></p>
							{#if n === 'git'}
								<p class="small">For the code of shop/web, shop/api and shop/worker.</p>
								{#if move.git}<p>Connected to git.example.com. <button type="button" class="link" onclick={() => { move.git = false; save(); }}>Disconnect</button></p>
								{:else}<button type="button" onclick={() => { move.git = true; save(); }}><PIcon name="git" /> Connect Git</button>{/if}
							{:else if n === 'payment'}
								<Field id="v-payment" label="PAYMENT_KEY for shop/api" type="password" noManager bind:value={move.payment} hint={move.from === 'coolify' ? 'It is locked in Coolify, so it cannot be read back.' : 'It points to a vault. The value is not stored in Dokploy.'} />
							{:else if n === 'worker'}
								<Field id="v-worker" label="Ready image for shop/worker" bind:value={move.workerImage} hint="Or add a Dockerfile to its repository and leave the app unticked until then." />
							{:else if n === 'strip'}
								<p class="small">Without the “strip-prefix” rule, addresses under /files may answer differently. Check it on the test link.</p>
								<label class="chk"><input type="checkbox" bind:checked={move.stripOk} onchange={save} /> Move it without the rule</label>
							{:else}
								<p class="small">registry.example.com asks for a login before ServerDock can fetch the image.</p>
								{#if move.registry}<p>Login saved. <button type="button" class="link" onclick={() => { move.registry = false; save(); }}>Remove</button></p>
								{:else}<button type="button" onclick={() => { move.registry = true; save(); }}><PIcon name="key" /> Add registry login</button>{/if}
							{/if}
						</li>
					{/each}
				</ul>
			{/if}
		</Card>

		<Card id="where" title="Where it goes">
			<div class="where">
				<div class="field">
					<label for="server">Server</label>
					<select id="server" bind:value={move.server} onchange={save} disabled={move.where === 'here'}>
						<option value="local">This server</option>
						{#if move.where === 'other'}<option value="web1">web1</option>{/if}
					</select>
					{#if move.where === 'here'}<p class="hint">Databases and Compose run on this server.</p>{/if}
				</div>
				<div class="field">
					<label for="env">Environment</label>
					<select id="env" bind:value={move.env} onchange={save}>
						<option value="production">production</option>
						<option value="staging">staging</option>
					</select>
				</div>
				{#each PROJECTS.filter(some) as p (p)}
					<Field id="name-{p}" label="Name for {p}" bind:value={() => move.names[p] ?? p, (v) => { move.names[p] = v; save(); }} />
				{/each}
			</div>
		</Card>
	</div>
</div>

<div class="stack">
	<Card id="order" title="Order and time">
		<p class="note">Copy and switch run from top to bottom. About {gb(data)} of data. The stop is the time an app does not answer when you switch it.</p>
		<ol role="list">
			{#each chosenGroups() as g, i (g.id)}
				<li>
					<span class="no">{i + 1}</span>
					<span class="what"><b>{g.name}</b>{#if g.with}<small>{g.with}</small>{/if}</span>
					<span class="est">{g.gb ? gb(g.gb) : 'No data'}<small>Stop: {g.stop}</small></span>
					<span class="move">
						<button type="button" aria-disabled={i === 0 ? 'true' : undefined} onclick={() => shift(g.id, -1)}><span class="up" aria-hidden="true"><PIcon name="chevron" /></span><span class="sr">Move {g.name} up</span></button>
						<button type="button" aria-disabled={i === chosenGroups().length - 1 ? 'true' : undefined} onclick={() => shift(g.id, 1)}><PIcon name="chevron" /><span class="sr">Move {g.name} down</span></button>
					</span>
				</li>
			{:else}
				<li class="none">Nothing is ticked yet.</li>
			{/each}
		</ol>
	</Card>
</div>

<style>
	.status {
		margin: 0;
		font-weight: 600;
	}
	.status:not(:empty) {
		margin: 0 0 0.875rem;
	}
	.cols {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 1.125rem;
		align-items: start;
		margin-bottom: 1.125rem;
	}
	.col {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 1.125rem;
	}
	.col :global(.panel ~ .panel) {
		margin-top: 0;
	}
	@media (max-width: 68rem) {
		.cols {
			grid-template-columns: minmax(0, 1fr);
		}
	}
	fieldset {
		margin: 0;
		padding: 0 0 0.75rem;
		border: 0;
		border-bottom: 1px solid var(--line);
		min-width: 0;
	}
	fieldset + fieldset {
		padding-top: 0.75rem;
	}
	fieldset:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	label {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
	}
	label input[type='checkbox'],
	label input[type='radio'] {
		width: 1rem;
		height: 1rem;
		flex: none;
		margin: 0;
		accent-color: var(--accent);
	}
	fieldset ul {
		margin: 0;
		padding: 0 0 0 1.625rem;
		list-style: none;
	}
	fieldset li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0 0.75rem;
		font-size: 0.875rem;
	}
	fieldset li label {
		flex: 1 1 9rem;
		min-width: 0;
	}
	.out {
		margin-top: 0.75rem;
		border-bottom: 0;
		padding-bottom: 0;
	}
	.out legend {
		float: left;
		width: 100%;
		padding: 0;
		font-weight: 700;
	}
	.out > :not(legend) {
		clear: both;
	}
	.out .row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0 0.75rem;
		min-height: var(--target);
		padding-left: 1.625rem;
	}
	.out label,
	.out p {
		margin: 0;
		padding-left: 1.625rem;
	}
	small {
		display: block;
		color: var(--faint);
		font-size: 0.8125rem;
		font-weight: 400;
	}
	.count {
		margin: 0 0 0.25rem;
		color: var(--faint);
	}
	.needs {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.needs li {
		padding: 0.875rem 0;
		border-bottom: 1px solid var(--line);
	}
	.needs li:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	.needs p {
		margin: 0 0 0.375rem;
	}
	.needs .t {
		display: flex;
		gap: 0.5rem;
	}
	.t .small {
		margin-left: auto;
		white-space: nowrap;
	}
	.needs :global(.field) {
		margin: 0;
	}
	.needs button:not(.link) {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
	}
	.where {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 12rem), 1fr));
		gap: 0 1rem;
		align-items: start;
	}
	ol {
		margin: 0;
		padding: 0;
		list-style: none;
		border-top: 1px solid var(--line);
	}
	ol li {
		display: grid;
		grid-template-columns: 1.5rem minmax(0, 1fr) 13rem auto;
		align-items: center;
		gap: 0.5rem 1rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	ol li:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	ol li.none {
		display: block;
		color: var(--muted);
	}
	.no {
		color: var(--faint);
	}
	.what b {
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	.move {
		display: flex;
		gap: 0.375rem;
	}
	.move button {
		display: grid;
		place-items: center;
		width: var(--target);
		padding: 0;
	}
	.up {
		display: grid;
		transform: rotate(180deg);
	}
	@media (max-width: 56.24rem) {
		ol li {
			grid-template-columns: 1.5rem minmax(0, 1fr) auto;
		}
		.est {
			grid-column: 2;
			grid-row: 2;
		}
		.move {
			grid-column: 3;
			grid-row: 1 / span 2;
			flex-direction: column;
		}
	}
</style>
