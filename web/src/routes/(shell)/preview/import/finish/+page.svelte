<script lang="ts">
	import Card from '../../../../../lib/Card.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { OUTSIDE, SERVICES, gb, plural } from '../../../../../lib/preview/import/data';
	import Head from '../../../../../lib/preview/import/Head.svelte';
	import Note from '../../../../../lib/preview/import/Note.svelte';
	import { allSwitched, chosenApps, chosenDomains, chosenGroups, droppedDomains, move, product, save, servesOutside, switchedCount } from '../../../../../lib/preview/import/move.svelte';

	const here = $derived(move.where === 'here');
	const domains = $derived(chosenDomains());
	const left = $derived(droppedDomains());
	const outside = $derived(servesOutside());
	/** Asked to keep it, but the old container does not answer. */
	const cutOff = $derived(here && move.outside === 'serve' && move.unreachable);
	const checkedDomains = $derived(outside ? [...domains, OUTSIDE.domain] : domains);
	const moved = $derived(chosenApps());
	const databases = $derived(SERVICES.filter((s) => s.kind === 'database' && moved.some((a) => a.services.includes(s.id) || (a.group === s.project && s.project !== 'blog'))).length);
	const data = $derived(+chosenGroups().reduce((n, g) => n + g.gb, 0).toFixed(1));
	let accept = $state(false);
	let acceptCut = $state(false);
	let message = $state('');
	let cutMessage = $state('');
	let looking = $state(false);
	let looked = $state('');
	function lookAgain() {
		if (looking) return;
		looking = true;
		looked = '';
		setTimeout(() => {
			looking = false;
			move.unreachable = false;
			acceptCut = false;
			cutMessage = '';
			looked = `ServerDock reaches the old container now. ${OUTSIDE.domain} stays up.`;
			save();
		}, 900);
	}
	let failedOnce = $state(false);
	let risk: RiskDialog | undefined = $state();
	let runner: RunDialog | undefined = $state();

	async function handOver() {
		message = cutMessage = '';
		if (cutOff && !acceptCut) {
			cutMessage = `Tick the box first, or check again: ${OUTSIDE.domain} will stop answering.`;
			return void document.getElementById('accept-cut')?.focus();
		}
		if (left.length && !accept) {
			message = `Tick the box first: ${left.join(', ')} will stop answering.`;
			return void document.getElementById('accept')?.focus();
		}
		const stopping = [...left, ...(cutOff ? [OUTSIDE.domain] : [])];
		const ok = await risk?.ask({
			title: 'Hand over ports 80 and 443 of this server?',
			happens: `ServerDock takes over the certificates, stops ${product()} and its proxy, takes ports 80 and 443 and checks every domain.${outside ? ` ${OUTSIDE.domain} is sent to the old container, which keeps running.` : ''} Visitors are interrupted for a few seconds.`,
			keeps: `If a domain does not answer, ${product()} gets the ports back by itself.${stopping.length ? ` ${stopping.join(', ')} will stop answering.` : ''}`,
			confirm: 'Hand over ports 80 and 443'
		});
		if (!ok) return;
		failedOnce = false;
		runner?.run({
			title: 'Handing over ports 80 and 443',
			steps: ['Take over the certificates', `Stop ${product()} and its proxy`, 'ServerDock takes ports 80 and 443', `Check ${plural(checkedDomains.length, 'domain')}`, `Keep ${product()} stopped`],
			done: `ServerDock has ports 80 and 443. All ${checkedDomains.length} domains answered.`,
			failed: `${domains.at(-1)} did not answer. ServerDock gave ports 80 and 443 back and started ${product()} and its proxy again.`,
			onDone: () => {
				move.handed = true;
				save();
			},
			onFail: () => (failedOnce = true)
		});
	}

	let rebuild = $state(false);
	let removeText = $state('');
	const PHRASE = $derived(`remove ${product()}`);
	let removed = $state(false);
	async function remove() {
		if (removeText.trim() !== PHRASE) return;
		const ok = await risk?.ask({
			title: `Remove ${product()} from this server now?`,
			happens: `${product()}, its proxy, its own database and its settings are deleted. This cannot be undone, and you can no longer go back to it.`,
			keeps: `${OUTSIDE.id} keeps running, and Docker’s Swarm mode stays on because it still uses it. The old data of moved apps stays until you delete it in Docker, Volumes.`,
			confirm: `Remove ${product()}`,
			danger: true
		});
		if (ok) removed = true;
	}
</script>

<svelte:head><title>Finish · ServerDock</title></svelte:head>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={runner} />

<Head step={5} title="Finish" sub={here ? (move.handed ? 'ServerDock serves your domains now.' : 'The last step gives ServerDock the web ports.') : 'What moved, and what you set up again.'} failure={here}>
	{#snippet actions()}
		{#if here && allSwitched() && !move.handed}<button type="button" class="primary" onclick={handOver}>Hand over ports 80 and 443</button>{/if}
	{/snippet}
</Head>

{#if !allSwitched()}
	<Note tone="warn" title="{chosenApps().length - switchedCount()} of {plural(chosenApps().length, 'app')} still to switch">
		<p>{here ? 'Ports 80 and 443 can change hands only when every chosen app is switched.' : 'This step opens when every chosen app is switched.'}</p>
		<div class="actions"><a class="primary" href="/preview/import/switch">Go to switch</a></div>
	</Note>
{:else if here && !move.handed}
	<div role="status">
		{#if failedOnce}
			<Note tone="error" title="Ports 80 and 443 went back to {product()} by itself">
				<p>{domains.at(-1)} did not answer through ServerDock. Your apps are served as before. Check that domain’s app, then try again.</p>
			</Note>
		{/if}
	</div>
	{#if cutOff}
		<div class="left first">
			<p><StatusIcon name="error" /> <b>The old container cannot be reached</b></p>
			<p>ServerDock cannot reach monitor/agent, so {OUTSIDE.domain} would stop answering. Nothing has been changed yet. Check that monitor/agent is running, then check again.</p>
			<button type="button" onclick={lookAgain}>{looking ? 'Checking…' : 'Check again'}</button>
			<label class="chk"><input id="accept-cut" type="checkbox" bind:checked={acceptCut} aria-describedby="cut-msg" /> Continue anyway: I accept that {OUTSIDE.domain} stops answering</label>
			<p id="cut-msg" class="error" role="status">{acceptCut ? '' : cutMessage}</p>
		</div>
	{/if}
	<p class="looked" role="status">{#if looked}<StatusIcon name="ok" /> {looked}{/if}</p>
	<Card id="hand" title="What happens">
		<ol>
			<li>ServerDock takes over the certificates {product()} has, so there is no gap.</li>
			<li>{product()} and its proxy stop. They are not deleted.</li>
			<li>ServerDock takes ports 80 and 443.</li>
			{#if outside}<li>{OUTSIDE.domain} is sent to the old container, which keeps running.</li>{/if}
			<li>Every domain is checked: {checkedDomains.join(', ')}.</li>
		</ol>
		<p>Visitors are interrupted for a few seconds. If a domain does not answer, it all goes back by itself.</p>
	</Card>
	{#if left.length}
		<div class="left">
			<p><StatusIcon name="warn" /> <b>{left.join(', ')} will stop answering</b></p>
			<p>You chose this. {product()}’s proxy will no longer serve it, and ServerDock does not. What runs behind it keeps running.</p>
			<label class="chk"><input id="accept" type="checkbox" bind:checked={accept} aria-describedby="accept-msg" /> I accept that {left.join(', ')} stops answering</label>
			<p id="accept-msg" class="error" role="status">{accept ? '' : message}</p>
		</div>
	{/if}
{:else}
	{#if here}
		<div class="stack">
			<Card id="result" title="Domains on ServerDock">
				<ul class="result" role="list">
					{#each domains as d (d)}<li><code>{d}</code><span><StatusIcon name="ok" /> Answers</span></li>{/each}
					{#if outside}<li><code>{OUTSIDE.domain}</code><span><StatusIcon name="ok" /> Answers, from the old container</span></li>{/if}
					{#each [...left, ...(cutOff ? [OUTSIDE.domain] : [])] as d (d)}<li><code>{d}</code><span><StatusIcon name="warn" /> Not served</span></li>{/each}
				</ul>
			</Card>
		</div>
	{/if}

	<div class="duo">
		<Card id="moved" title="What moved">
			<dl>
				<div><dt>Apps</dt><dd>{moved.length}</dd></div>
				<div><dt>Databases</dt><dd>{databases}</dd></div>
				<div><dt>Domains</dt><dd>{domains.length}</dd></div>
				<div><dt>Data</dt><dd>{gb(data)}</dd></div>
			</dl>
		</Card>
		<Card id="again" title="Set up again">
			<ul class="todo">
				<li><b>Webhooks:</b> add the new address at your Git host for shop/web, shop/api and shop/worker.</li>
				<li><b>Pull request previews:</b> switch them on for shop/web.</li>
				<li><b>Scheduled jobs:</b> turn on send-invoices for shop/api and watch its first run.</li>
				<li><b>People:</b> invite them again in <a href="/settings/people">Settings, People</a>.</li>
			</ul>
		</Card>
	</div>

	<div class="stack after">
		<Card id="outside" title="Runs outside ServerDock">
			<p><b>{OUTSIDE.id}</b> <code>{OUTSIDE.domain}</code></p>
			<p>
				{#if !here}Runs on the old server. No deploys and no backups here.
				{:else if outside}Served by ServerDock. No deploys and no backups here.
				{:else}Still running, but its domain is not served. No deploys and no backups here.{/if}
			</p>
			<button type="button" class="link" onclick={() => (rebuild = true)}>Rebuild it in ServerDock</button>
			<p class="note" role="status">{rebuild ? 'Preview: this opens a new app with its image and variables. It gets no full rights on the server.' : ''}</p>
		</Card>
	</div>

	{#if here}
		<div class="stack after">
			<Card id="old" title={removed ? `${product()} is removed` : `${product()} is stopped, not deleted`}>
				{#if removed}
					<p>Its containers, database and settings are gone. {OUTSIDE.id} keeps running, and Docker’s Swarm mode stays on because it still uses it.</p>
				{:else}
					<p>It still uses about 1.4 GB of disk for its images, database and settings. The old data of moved apps uses another {gb(data)}.</p>
					<p>If you remove it, Docker’s Swarm mode stays on because {OUTSIDE.id} still uses it.</p>
					<div class="remove">
						<p><b>Remove {product()} later</b></p>
						<p class="note">The button opens in 7 days, after you have seen that all is well. To remove it now, type {PHRASE}.</p>
						<Field id="rm" label="Type {PHRASE} to remove it now" bind:value={removeText} />
						<button type="button" class="danger-confirm" aria-disabled={removeText.trim() === PHRASE ? undefined : 'true'} onclick={remove}>Remove {product()}</button>
					</div>
				{/if}
			</Card>
		</div>
	{:else}
		<div class="stack after">
			<Card id="old" title="The old server is not changed">
				<p>The moved apps are stopped, not deleted. Keep this server on: {OUTSIDE.id} and {OUTSIDE.domain} still run there.</p>
			</Card>
		</div>
	{/if}
{/if}

<style>
	ol,
	.todo {
		margin: 0 0 0.875rem;
		padding-left: 1.25rem;
	}
	ol li,
	.todo li {
		margin-bottom: 0.375rem;
		overflow-wrap: anywhere;
	}
	.left {
		margin-top: 1.125rem;
		padding: 0.875rem 1.25rem;
		border: 1px solid var(--amber);
		border-radius: 0.75rem;
	}
	.left.first {
		margin: 0 0 1.125rem;
		border-color: var(--red);
	}
	.looked {
		display: flex;
		gap: 0.5rem;
		margin: 0;
		font-weight: 600;
	}
	.looked:not(:empty) {
		margin: 0 0 1.125rem;
	}
	.left p {
		margin: 0 0 0.375rem;
	}
	.left p:first-child {
		display: flex;
		gap: 0.5rem;
	}
	.left .error {
		margin: 0;
	}
	.chk {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
	}
	.chk input {
		width: 1rem;
		height: 1rem;
		flex: none;
		margin: 0;
		accent-color: var(--accent);
	}
	.result {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(100%, 20rem), 1fr));
		gap: 0 2rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.result li {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		gap: 0 1rem;
		padding: 0.375rem 0;
		border-bottom: 1px solid var(--line);
	}
	.result span {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		font-weight: 550;
	}
	dl {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 0.75rem;
		margin: 0 0 0.875rem;
	}
	dt {
		color: var(--faint);
		font-size: 0.6875rem;
		font-weight: 600;
		letter-spacing: 0.09em;
		text-transform: uppercase;
	}
	dd {
		margin: 0;
		font-size: 1.375rem;
		font-weight: 600;
		letter-spacing: -0.03em;
		white-space: nowrap;
	}
	@media (max-width: 30rem) {
		dl {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}
	.after {
		margin-top: 1.125rem;
	}
	.remove {
		max-width: 26rem;
		margin-top: 1rem;
	}
	.remove p {
		margin: 0 0 0.5rem;
	}
</style>
