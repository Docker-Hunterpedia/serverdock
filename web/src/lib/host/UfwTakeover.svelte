<script lang="ts">
	// "Turn ufw off and use this firewall" (plan 0050 D9). ufw stays on until Keep. What gets wider or is lost is named
	// and takes its own tick; nothing this firewall cannot express counts as "everybody".
	import { tick, untrack } from 'svelte';
	import Card from '../Card.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import { addressList, closing, portName, portWords, ruleLines, type Firewall, type FwSet } from './firewall';

	type Props = {
		ufw: NonNullable<Firewall['ufw']>;
		firewall: Firewall;
		onask: (title: string, confirm: string, happens: string, next: FwSet, lines: string[], warnings: string[]) => void;
	};
	let { ufw, firewall, onask }: Props = $props();
	let keep: string[] = $state(untrack(() => [...ufw.keep]));
	let addresses = $state(untrack(() => ufw.addresses.join(', ')));
	let ticks: string[] = $state([]);
	let error = $state('');

	const list = $derived(addressList(addresses));
	const others = $derived(firewall.ports.filter((p) => p.owner === 'other'));
	// What this lets more people into than ufw does.
	const wider = $derived(
		ufw.ports.filter((p) => {
			if (p.everybody) return false;
			const isSsh = p.port.startsWith('tcp/') && firewall.ssh_ports.includes(Number(p.port.slice(4)));
			return !(isSsh && list.length && list.every((a) => p.from.includes(a)));
		})
	);
	// The service beside the number: "tcp/22 (SSH)".
	const named = (name: string) => {
		const p = firewall.ports.find((x) => portName(x) === name);
		return p ? `${name} (${portWords(p).title})` : name;
	};
	let form: HTMLFormElement | undefined = $state();
	const needed = $derived([...wider.map((p) => p.port), ...ufw.lost.map((_, i) => `lost ${i}`)]);

	function go(e: SubmitEvent) {
		e.preventDefault();
		error = needed.every((n) => ticks.includes(n)) ? '' : 'Tick each line above that you accept.';
		if (error) {
			void tick().then(() => form?.querySelector<HTMLInputElement>('input[aria-invalid="true"]')?.focus());
			return;
		}
		const next: FwSet = { on: true, ssh: list.length ? 'these' : 'everybody', addresses: list, keep: [...keep], replace_ufw: true, ufw_seen: ufw.seen, ufw_wider: wider.map((p) => p.port), ufw_lost: ufw.lost.length };
		const closes = closing(firewall, next.keep).map((p) => `${portName(p)} (${portWords(p).title})`);
		onask('Turn ufw off and use this firewall?', 'Use this firewall', 'ufw stays on while you try the new rules. It is turned off only when you press Keep.', next, ruleLines(firewall, next), closes.length ? [`This closes ${closes.join(', ')}.`] : []);
	}
</script>

<div class="stack">
	<Card id="ufw" title="ufw is on" landmark={false} testid="fw-ufw">
		{#if ufw.docker}
			<p><StatusIcon name="warn" /> ufw also guards ports of Docker containers, or its rules could not be read. Nothing here replaces that, so ufw is not turned off from the dashboard.</p>
			<p>To do it yourself, first check which containers publish ports and who must not reach them, then run on the server: <code>sudo ufw disable</code>. That leaves the FORWARD policy at ACCEPT, so then run <code>sudo iptables -P FORWARD DROP</code> and <code>sudo ip6tables -P FORWARD DROP</code>.</p>
		{:else if ufw.blocked.length}
			<p><StatusIcon name="warn" /> ufw has something that cannot be carried over exactly, so ufw stays on:</p>
			<ul>{#each ufw.blocked as line, i (i)}<li><code>{line}</code></li>{/each}</ul>
			<p>Take these out of ufw's files or rules on the server if they are not needed, then open this page again.</p>
		{:else}
			<p>A packet must pass ufw, a firewall already on this server, and this one, so only one of them can be on. You can turn ufw off and use this one.</p>
			<form bind:this={form} onsubmit={go} novalidate>
				{#if others.length}
					<fieldset>
						<legend>Keep open</legend>
						{#each others as p (portName(p))}<label class="tick"><input type="checkbox" bind:group={keep} value={portName(p)} /> {portName(p)} · {portWords(p).title}</label>{/each}
					</fieldset>
				{/if}
				<div class="field">
					<label for="ufw-addr">Addresses that may use SSH</label>
					<input id="ufw-addr" bind:value={addresses} autocomplete="off" spellcheck="false" aria-describedby="ufw-addr-hint" />
					<p class="hint" id="ufw-addr-hint">Empty: everybody.</p>
				</div>
				{#if ufw.closing.length}<p>ufw allows {ufw.closing.join(', ')}, where nothing listens. These close.</p>{/if}
				{#if wider.length}
					<fieldset>
						<legend>These get wider: everybody can reach them</legend>
						{#each wider as p (p.port)}<label class="tick"><input type="checkbox" bind:group={ticks} value={p.port} aria-invalid={error && !ticks.includes(p.port) ? 'true' : undefined} aria-describedby={error && !ticks.includes(p.port) ? 'ufw-error' : undefined} /> {named(p.port)} becomes open to everybody{p.from.length ? ` (ufw: from ${p.from.join(', ')})` : ''}</label>{/each}
					</fieldset>
				{/if}
				{#if ufw.lost.length}
					<fieldset>
						<legend>These ufw rules are lost</legend>
						{#each ufw.lost as line, i (i)}<label class="tick"><input type="checkbox" bind:group={ticks} value={`lost ${i}`} aria-invalid={error && !ticks.includes(`lost ${i}`) ? 'true' : undefined} aria-describedby={error && !ticks.includes(`lost ${i}`) ? 'ufw-error' : undefined} /> <code>{line}</code></label>{/each}
					</fieldset>
				{/if}
				<div role="alert" id="ufw-error">{#if error}<p class="error"><StatusIcon name="error" /> {error}</p>{/if}</div>
				<button type="submit">Turn ufw off and use this firewall</button>
			</form>
		{/if}
	</Card>
</div>

<style>
	li {
		overflow-wrap: anywhere;
	}
	fieldset {
		margin: 0 0 1rem;
		padding: 0;
		border: 0;
	}
	legend {
		padding: 0;
		font-weight: 600;
	}
	.tick {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
		overflow-wrap: anywhere;
	}
	.tick input {
		flex: none;
		width: 1.125rem;
		height: 1.125rem;
		margin: 0;
		accent-color: var(--text);
	}
</style>
