<script lang="ts">
	// PREVIEW (phase 3): the simple firewall page.
	import { page } from '$app/state';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { apply, back, firewall, keep, rulesOf, type Reach, type Rules } from '../../../../../lib/preview/firewall.svelte';

	const name = $derived(page.params.name ?? 'local');
	const server = $derived(name === 'local' ? 'this server' : name);
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let ssh = $state(firewall.now.ssh);
	let addresses = $state(firewall.now.addresses);
	const waiting = $derived(!!firewall.before);
	const clock = $derived(`${Math.floor(firewall.left / 60)}:${String(firewall.left % 60).padStart(2, '0')}`);

	async function change(title: string, confirm: string, happens: string, next: Rules, lines = rulesOf(next)) {
		if (waiting) return;
		const ok = await risk?.ask({ title, happens, keeps: 'If you do not press Keep within 60 seconds, the old rules come back by themselves.', lines, confirm });
		if (!ok) return;
		job?.run({
			title: title.replace('?', ''),
			steps: ['Saving the old rules', 'Applying the new rules', 'Checking that ServerDock still answers'],
			done: 'Applied. Close this and press Keep, or it goes back by itself.',
			failed: 'The rules were not applied. The old rules are still in place.',
			onDone: () => apply(next)
		});
	}
	const power = () => {
		const on = !firewall.now.on;
		void change(
			`Turn the firewall ${on ? 'on' : 'off'} on ${server}?`,
			`Turn firewall ${on ? 'on' : 'off'}`,
			on ? 'Only the ports below can be reached from the internet.' : 'Every open port can be reached from the internet.',
			{ ...firewall.now, on, ssh, addresses }
		);
	};
	const saveSsh = (e: SubmitEvent) => {
		e.preventDefault();
		void change(`Change who may use SSH on ${server}?`, 'Change SSH access', ssh === 'everybody' ? 'Every address may try to sign in.' : 'Only the addresses below may sign in with SSH.', { ...firewall.now, ssh, addresses });
	};
	const reach = (to: Reach) =>
		void change(
			`${to === 'Closed' ? 'Close' : to === 'Open' ? 'Open' : 'Limit'} port 9000 of shop / api?`,
			to === 'Closed' ? 'Close port 9000' : to === 'Open' ? 'Open port 9000' : 'Make it local only',
			`shop / api restarts and ${to === 'Closed' ? 'no longer publishes the port' : to === 'Open' ? 'publishes it to the internet' : 'answers on this server only'}.`,
			{ ...firewall.now, app: to },
			[to === 'Closed' ? 'ports: (none)' : to === 'Open' ? 'ports: 0.0.0.0:9000 -> 9000' : 'ports: 127.0.0.1:9000 -> 9000']
		);
</script>

<svelte:head><title>Firewall · {server} · ServerDock</title></svelte:head>

{#if waiting}
	<div class="keep" role="group" aria-label="Keep this change">
		<p><StatusIcon name="warn" /> <b>Keep this change?</b> <span>It goes back by itself in <span class="clock">{clock}</span></span></p>
		<div class="btns">
			<button type="button" class="primary" onclick={keep}>Keep</button>
			<button type="button" onclick={() => back()}>Go back</button>
		</div>
	</div>
{/if}
<p class="said" role="status">{#if firewall.said}<StatusIcon name="info" /> {firewall.said}{/if}</p>

<div class="stack">
	<Card id="fw" title="Firewall" landmark={false}>
		<div class="textrow">
			<p class="state">
				{#if firewall.now.on}<Badge icon="ok" word="On" /> <span>Only the ports listed below get in.</span>
				{:else}<Badge icon="warn" word="Off" /> <span>Every open port can be reached from the internet.</span>{/if}
			</p>
			<button type="button" class={firewall.now.on || waiting ? '' : 'primary'} onclick={power} aria-disabled={waiting ? 'true' : undefined}>Turn firewall {firewall.now.on ? 'off' : 'on'}</button>
		</div>
	</Card>
</div>

<div class="duo">
	<Card id="reach" title="What can be reached from the internet" landmark={false}>
		<ul class="ports" role="list">
			<li><code>22</code><span>SSH<span class="small">{firewall.now.on && firewall.now.ssh === 'these' ? 'These addresses only' : 'Everybody'}</span></span><Badge symbol="●" word="Open" /></li>
			<li><code>80</code><span>Websites<span class="small">ServerDock’s proxy</span></span><Badge symbol="●" word="Open" /></li>
			<li><code>443</code><span>Websites, encrypted<span class="small">ServerDock’s proxy</span></span><Badge symbol="●" word="Open" /></li>
			<li>
				<code>9000</code><span>shop / api<span class="small">This app publishes the port itself</span></span><Badge symbol={firewall.now.app === 'Open' ? '●' : '○'} word={firewall.now.app} />
				{#if firewall.now.app !== 'Closed'}
					<div class="choices9">
						{#if firewall.now.app === 'Open'}<button type="button" onclick={() => reach('Local only')}>Local only<span class="sr"> for port 9000</span></button>{:else}<button type="button" onclick={() => reach('Open')}>Open again</button>{/if}
						<button type="button" onclick={() => reach('Closed')}>Close<span class="sr"> port 9000</span></button>
					</div>
				{:else}<div class="choices9"><button type="button" onclick={() => reach('Open')}>Open again</button></div>{/if}
			</li>
		</ul>
		<p class="honest"><StatusIcon name="info" /> Ports that Docker publishes do not pass this firewall; close them here on the app.</p>
	</Card>

	<Card id="ssh" title="Who may use SSH" landmark={false}>
		<form onsubmit={saveSsh}>
			<label class="radio"><input type="radio" bind:group={ssh} value="everybody" /> Everybody</label>
			<label class="radio"><input type="radio" bind:group={ssh} value="these" /> These addresses only</label>
			{#if ssh === 'these'}
				<div class="field">
					<label for="addr">Addresses</label>
					<input id="addr" bind:value={addresses} autocomplete="off" spellcheck="false" aria-describedby="addr-hint" />
					<p class="hint" id="addr-hint">Separate them with commas. You are connected from 198.51.100.7.</p>
				</div>
			{/if}
			{#if !firewall.now.on}<p class="hint">This starts to apply when the firewall is on.</p>{/if}
			<button type="submit" aria-disabled={waiting ? 'true' : undefined}>Save</button>
		</form>
	</Card>
</div>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.keep {
		position: sticky;
		top: calc(var(--bar-height) + 0.5rem);
		z-index: 6;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.keep p {
		margin: 0;
	}
	.clock {
		font-weight: 700;
		font-variant-numeric: tabular-nums;
	}
	.btns {
		display: flex;
		gap: 0.5rem;
	}
	.said {
		margin: 0;
	}
	.said:not(:empty) {
		margin: 0 0 1rem;
		font-weight: 600;
	}
	.state {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.625rem;
		margin: 0;
	}
	.ports {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.ports li {
		display: grid;
		grid-template-columns: 3.25rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.25rem 0.75rem;
		padding: 0.625rem 0;
		border-bottom: 1px solid var(--line);
	}
	.choices9 {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		grid-column: 2 / -1;
	}
	.honest {
		display: flex;
		gap: 0.5rem;
		margin: 0.875rem 0 0;
		color: var(--muted);
	}
	.radio {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
	}
	.radio input {
		width: 1.125rem;
		height: 1.125rem;
		margin: 0;
		accent-color: var(--text);
	}
	form .field {
		margin: 0.5rem 0 1rem;
	}
	form > button {
		margin-top: 0.5rem;
	}
</style>
