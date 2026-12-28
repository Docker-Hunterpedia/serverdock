<script lang="ts">
	// PREVIEW (phase 3, D4): a copy of a project with its real data, on another server.
	import { tick } from 'svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';

	const PARTS = [
		{ id: 'services', label: 'Services', detail: 'web, api, worker', gb: 1.1, always: true },
		{ id: 'variables', label: 'Variables', detail: '14 variables, 4 of them secret', gb: 0, always: true },
		{ id: 'databases', label: 'Databases with their data', detail: 'db (Postgres 2.4 GB), cache (Redis 0.1 GB)', gb: 2.5 },
		{ id: 'volumes', label: 'Volumes', detail: 'uploads (files your users added)', gb: 6.8 }
	];
	const SERVERS = [
		{ id: 'web1', free: 38 },
		{ id: 'web2', free: 7 },
		{ id: 'db1', free: 61 }
	];
	const SECRETS = [
		{ name: 'SMTP_PASSWORD', what: 'Sends mail', danger: 'The copy could send real mail to your real customers.' },
		{ name: 'STRIPE_SECRET_KEY', what: 'Takes payments', danger: 'The copy could charge real cards.' },
		{ name: 'SESSION_SECRET', what: 'Signs logins', danger: 'A login from one copy would work on the other.' },
		{ name: 'S3_SECRET_KEY', what: 'Stores files', danger: 'The copy could change or delete real files.' }
	];

	let target = $state('web1');
	let name = $state('shop-staging');
	let chosen = $state(['services', 'variables', 'databases', 'volumes']);
	let choice: Record<string, string> = $state({ SMTP_PASSWORD: 'empty', STRIPE_SECRET_KEY: 'empty', SESSION_SECRET: 'new', S3_SECRET_KEY: 'empty' });
	let fresh: Record<string, string> = $state({ STRIPE_SECRET_KEY: '', SMTP_PASSWORD: '', SESSION_SECRET: 'generated-for-the-copy', S3_SECRET_KEY: '' });
	let nameError = $state('');
	let result = $state<'' | 'done' | 'failed'>('');
	/** What the last copy was called and where it went, whatever the fields say now. */
	let done = $state({ name: '', target: '' });
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();

	const need = $derived(Math.round(PARTS.filter((p) => chosen.includes(p.id)).reduce((n, p) => n + p.gb, 0) * 1.2 * 10) / 10);
	const free = $derived(SERVERS.find((s) => s.id === target)!.free);
	const fits = $derived(need <= free);
	const data = $derived(chosen.includes('databases') || chosen.includes('volumes'));

	async function copy(e: SubmitEvent) {
		e.preventDefault();
		nameError = /^[a-z][a-z0-9-]{1,30}$/.test(name) ? (['shop', 'blog', 'internal'].includes(name) ? 'A project with this name exists.' : '') : 'Use small letters, numbers and dashes, such as shop-staging.';
		if (nameError) {
			await tick();
			document.getElementById('st-name')?.focus();
			return;
		}
		if (!fits) return;
		const ok = await risk?.ask({
			title: `Copy shop to ${name} on ${target}?`,
			happens: `${data ? 'Real data is copied, including personal data of your users. ' : ''}${SECRETS.filter((s) => choice[s.name] === 'keep').length ? 'Some real keys are kept in the copy.' : 'No real key is kept in the copy.'}`,
			keeps: 'The project shop is only read. It keeps running.',
			confirm: `Copy shop to ${name}`
		});
		if (!ok) return;
		result = '';
		done = { name, target };
		job?.run({
			title: `Copying shop to ${name}`,
			steps: ['Checking free space', 'Creating the project', ...(chosen.includes('databases') ? ['Copying the databases'] : []), ...(chosen.includes('volumes') ? ['Copying the volumes'] : []), 'Starting with schedules off', 'Setting up the staging address'],
			done: `${name} is running on ${target}.`,
			failed: `The copy did not finish, so ${name} was removed from ${target}. The project shop was not changed.`,
			onDone: () => (result = 'done'),
			onFail: () => (result = 'failed')
		});
	}
</script>

	<form onsubmit={copy} novalidate>
		<div class="duo">
			<Card id="where" title="From and to" landmark={false}>
				<div class="field"><label for="st-project">Project to copy</label><select id="st-project"><option>shop</option></select></div>
				<div class="field">
					<label for="st-server">Server for the copy</label>
					<select id="st-server" bind:value={target}>{#each SERVERS as s (s.id)}<option value={s.id}>{s.id} ({s.free} GB free)</option>{/each}</select>
				</div>
				<Field id="st-name" label="Name of the copy" bind:value={name} error={nameError} />
			</Card>

			<Card id="what" title="What to copy" landmark={false}>
				{#each PARTS as p (p.id)}
					<label class="part"><input type="checkbox" bind:group={chosen} value={p.id} disabled={p.always} /> <span><b>{p.label}</b><span class="small">{p.detail}</span></span><span class="size">{p.gb ? `${p.gb} GB` : '<1 MB'}</span></label>
				{/each}
				<div class="space" role="status">
					{#if fits}<p><StatusIcon name="ok" /> Needs about {need} GB with room to work. {target} has {free} GB free.</p>
					{:else}<p><StatusIcon name="error" /> Not enough space: needs about {need} GB, {target} has {free} GB. Choose another server or copy less.</p>{/if}
				</div>
			</Card>
		</div>

		<div class="warnbox">
			<p><StatusIcon name="warn" /> <b>This copies real things.</b></p>
			<ul>
				{#if data}<li>Personal data of your users is copied. The same rules apply to the copy as to the original.</li>{/if}
				<li>Mail and payment keys are real. Decide below for each secret.</li>
				<li>Schedules (timed jobs) are off in the copy, so nothing is sent or billed on a timer.</li>
			</ul>
		</div>

		<Card id="secrets" title="Secret variables" landmark={false}>
			<ul class="secrets" role="list">
				{#each SECRETS as s (s.name)}
					<li>
						<span><code>{s.name}</code><span class="small">{s.what}</span></span>
						<div class="field">
							<label for="v-{s.name}">In the copy<span class="sr">: {s.name}</span></label>
							<select id="v-{s.name}" bind:value={choice[s.name]}>
								<option value="empty">Leave it empty</option>
								<option value="new">Use a new value</option>
								<option value="keep">Keep the real value</option>
							</select>
						</div>
						<div class="extra">
							{#if choice[s.name] === 'keep'}<p><StatusIcon name="warn" /> {s.danger}</p>
							{:else if choice[s.name] === 'new'}<Field id="nv-{s.name}" label="New value" type="password" noManager bind:value={fresh[s.name]} hint="A test key from the provider, for example." />
							{:else}<p class="small">That part of the app will not work in the copy.</p>{/if}
						</div>
					</li>
				{/each}
			</ul>
		</Card>

		<div class="stack">
			<Card id="domain" title="Address of the copy" landmark={false}>
				<p><code class="brk">shop.example.com</code> stays as it is. The copy gets <code class="brk">staging.shop.example.com</code> with a sign-in in front, so visitors and search engines do not get in.</p>
				<button type="submit" class={result === 'done' ? '' : 'primary'} aria-disabled={fits ? undefined : 'true'}>Copy to staging…</button>
			</Card>
		</div>
		<div role="status">
			{#if result === 'done'}
				<div class="result">
					<h2><StatusIcon name="ok" /> {done.name} is ready</h2>
					<p>It runs on {done.target} at <code class="brk">https://staging.shop.example.com</code>. A sign-in is in front of it. Its schedules are off.</p>
					<a class="primary" href="/preview/project">Open {done.name}</a>
				</div>
			{:else if result === 'failed'}
				<div class="result bad">
					<h2><StatusIcon name="error" /> The copy did not finish</h2>
					<p>{done.name} was removed from {done.target}. The project shop was not changed.</p>
				</div>
			{/if}
		</div>
	</form>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.part {
		display: grid;
		grid-template-columns: auto minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.75rem;
		min-height: var(--target);
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.part input {
		width: 1.25rem;
		height: 1.25rem;
		margin: 0;
		accent-color: var(--text);
	}
	.size {
		color: var(--muted);
		white-space: nowrap;
	}
	.space p {
		margin: 0.75rem 0 0;
	}
	.warnbox {
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
	}
	.warnbox p {
		margin: 0;
	}
	.warnbox ul {
		margin: 0.375rem 0 0;
		padding-left: 1.25rem;
	}
	.secrets {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.secrets li {
		display: grid;
		grid-template-columns: minmax(0, 14rem) minmax(0, 14rem) minmax(0, 1fr);
		gap: 0.5rem 1.25rem;
		align-items: start;
		padding: 0.75rem 0;
		border-bottom: 1px solid var(--line);
	}
	.secrets li:first-child {
		padding-top: 0;
	}
	.secrets li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.secrets .field,
	.extra :global(.field) {
		margin: 0;
	}
	.extra p {
		margin: 1.625rem 0 0;
	}
	@media (max-width: 56.24rem) {
		.secrets li {
			grid-template-columns: minmax(0, 1fr);
		}
		.extra p {
			margin: 0;
		}
	}
	.result {
		margin-top: 1.125rem;
		padding: 1.25rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
	}
	.result.bad {
		border: 2px solid var(--red);
	}
	.result h2 {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
</style>
