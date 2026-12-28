<script lang="ts">
	// PREVIEW (phase 3): the terminal on the server, off and on.
	import { page } from '$app/state';
	import Card from '../../../../../lib/Card.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { USERS, settings } from '../../../../../lib/preview/settings.svelte';

	const name = $derived(page.params.name ?? 'local');
	const server = $derived(name === 'local' ? 'this server' : name);
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let user = $state(settings.terminalUser);
	let command = $state('');
	let output: { cmd: string; text: string }[] = $state([]);

	async function turn(on: boolean) {
		const ok = await risk?.ask({
			title: `Turn the terminal ${on ? 'on' : 'off'} on ${server}?`,
			happens: on ? `Administrators get a command line as the user ${user}. Whoever takes over the dashboard can use it.` : 'Open terminals close now.',
			keeps: on ? 'Each new terminal asks for a code again.' : 'Nothing on the server is removed.',
			confirm: `Turn terminal ${on ? 'on' : 'off'}`,
			danger: on
		});
		if (!ok) return;
		job?.run({
			title: `Turning the terminal ${on ? 'on' : 'off'}`,
			steps: ['Asking the server', 'Checking its state'],
			done: on ? `The terminal is on for the user ${user}.` : 'The terminal is off.',
			failed: 'The server refused, so nothing changed.',
			onDone: () => {
				settings.terminalOn = on;
				settings.terminalUser = user;
				output = [];
			}
		});
	}
	function send(e: SubmitEvent) {
		e.preventDefault();
		if (!command.trim()) return;
		output = [...output, { cmd: command, text: 'This is a preview, so no command runs.' }];
		command = '';
	}
</script>

<svelte:head><title>Terminal · {server} · ServerDock</title></svelte:head>

{#if !settings.terminalOn}
	<Card id="term-off" title="Terminal on the server" landmark={false}>
		<div class="off">
			<p><b>The terminal is off.</b></p>
			<p class="note">Turned on, administrators can type commands on {server}, so whoever takes over the dashboard can too.</p>
			<div class="field">
				<label for="tuser">Linux user it runs as</label>
				<select id="tuser" bind:value={user}>{#each USERS as u (u)}<option>{u}</option>{/each}</select>
			</div>
			<button type="button" class="primary" onclick={() => turn(true)}>Turn on terminal</button>
		</div>
	</Card>
{:else}
	<Card id="term-on" title="{settings.terminalUser} on {server}" landmark={false}>
		{#snippet actions()}<button type="button" onclick={() => turn(false)}>Turn off</button>{/snippet}
		<div class="term">
			<pre><span class="p">{settings.terminalUser}@{name === 'local' ? 'panel' : name}:~$</span> uptime
 14:32:07 up 9 days, 3:12, 1 user, load average: 0.32, 0.28, 0.25
<span class="p">{settings.terminalUser}@{name === 'local' ? 'panel' : name}:~$</span> df -h /
Filesystem      Size  Used Avail Use% Mounted on
/dev/sda1        40G   27G   13G  68% /
{#each output as o, i (i)}<span class="p">{settings.terminalUser}@{name === 'local' ? 'panel' : name}:~$</span> {o.cmd}
{o.text}
{/each}</pre>
			<form onsubmit={send}>
				<label for="cmd"><span class="sr">Command</span><span aria-hidden="true">$</span></label>
				<input id="cmd" bind:value={command} autocomplete="off" spellcheck="false" autocapitalize="none" />
			</form>
		</div>
	</Card>
{/if}

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.off {
		max-width: 34rem;
	}
	.off p {
		margin: 0 0 0.75rem;
	}
	.off .field {
		max-width: 18rem;
	}
	.term {
		border: 1px solid var(--line);
		border-radius: 0.625rem;
		background: var(--code-bg);
		color: var(--code-text);
		font: 0.8125rem/1.6 var(--mono);
	}
	pre {
		margin: 0;
		padding: 0.875rem 1rem 0.25rem;
		font: inherit;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.p {
		font-weight: 700;
	}
	form {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		padding: 0 1rem 0.75rem;
	}
	input {
		flex: 1;
		min-width: 0;
		min-height: var(--target);
		padding: 0 0.5rem;
		border: 1px solid var(--field);
		border-radius: 0.375rem;
		background: transparent;
		color: inherit;
		font: inherit;
	}
</style>
