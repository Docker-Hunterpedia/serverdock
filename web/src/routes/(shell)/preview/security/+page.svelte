<script lang="ts">
	// PREVIEW (phase 3, C): what needs attention first.
	import { goto } from '$app/navigation';
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { firewall } from '../../../../lib/preview/firewall.svelte';
	import { preview } from '../../../../lib/preview/flags.svelte';
	import { settings } from '../../../../lib/preview/settings.svelte';
	import Notice from '../../../../lib/preview/security/Notice.svelte';
	import { deps } from '../../../../lib/preview/security/deps.svelte';
	import { past } from '../../../../lib/preview/security/eos';
	import '../../../../lib/preview/security/ssh.svelte';
	import { fixable, problems, vulns } from '../../../../lib/preview/security/vulns.svelte';

	const attacked = $derived(problems('local').filter((v) => v.attacked).length);
	const waiting = $derived(fixable('local').length);
	const checked = $derived(deps.apps.filter((a) => a.on));
	const depFound = $derived(checked.reduce((n, a) => n + a.found.length, 0));

	type Line = { icon: 'error' | 'warn' | 'info'; level: string; text: string; detail: string; button: string; to: string };
	const lines = $derived<Line[]>([
		...(attacked
			? [{ icon: 'error' as const, level: 'Act now', text: attacked === 1 ? '1 problem on this server is used in real attacks' : `${attacked} problems on this server are used in real attacks`, detail: 'Attackers are known to use them today.', button: 'See the problems', to: '/preview/security/vulnerabilities?show=attacked' }]
			: []),
		...(waiting
			? [{ icon: 'warn' as const, level: 'Soon', text: waiting === 1 ? '1 security update is waiting' : `${waiting} security updates are waiting`, detail: 'Installing them closes known problems.', button: 'Review the updates', to: '/preview/security/vulnerabilities?show=fixable' }]
			: []),
		{ icon: 'warn' as const, level: 'Soon', text: `${past()} things no longer get security fixes`, detail: 'Node.js 20, PostgreSQL 14 and Docker 28 on web1.', button: 'See what ended', to: '/preview/security/end-of-support' },
		...(settings.passwordSignIn
			? [{ icon: 'warn' as const, level: 'Soon', text: 'SSH accepts passwords', detail: 'Passwords can be guessed. A key cannot.', button: 'Protect SSH', to: '/preview/security/ssh' }]
			: []),
		...(firewall.now.on ? [] : [{ icon: 'warn' as const, level: 'Soon', text: 'The firewall on this server is off', detail: 'Every open port can be reached from the internet.', button: 'Open the firewall', to: '/servers/local/firewall' }]),
		...(checked.length === 0
			? [{ icon: 'info' as const, level: 'Optional', text: 'The packages inside your apps are not checked', detail: 'You can turn this on for each app.', button: 'Choose apps', to: '/preview/security/dependencies' }]
			: depFound
				? [{ icon: 'warn' as const, level: 'Soon', text: `${depFound} problems in the packages of your apps`, detail: 'Fixed by updating the app’s packages.', button: 'See the apps', to: '/preview/security/dependencies' }]
				: [])
	]);
</script>

<svelte:head><title>ShieldDock security · ServerDock</title></svelte:head>

{#if preview.fail}
	<Notice>Some sources could not be read. What is shown may be out of date, and web1 is <b>unknown</b>, not safe.</Notice>
{/if}

<dl class="strip">
	<div>
		<dt>Used in attacks</dt>
		<dd><a class="fig" class:bad={attacked > 0} href="/preview/security/vulnerabilities?show=attacked">{attacked}</a><span class="small">{preview.fail ? 'From a list 9 days old' : 'This server'}</span></dd>
	</div>
	<div>
		<dt>Fixable now</dt>
		<dd><a class="fig" href="/preview/security/vulnerabilities?show=fixable">{waiting}</a><span class="small">A waiting update fixes them</span></dd>
	</div>
	<div>
		<dt>Support ended</dt>
		<dd><a class="fig" href="/preview/security/end-of-support">{past()}</a><span class="small">System, databases, apps</span></dd>
	</div>
	<div>
		<dt>Failed sign-ins</dt>
		<dd><a class="fig" href="/preview/security/ssh">{preview.fail ? 'Unknown' : '214'}</a><span class="small">{preview.fail ? 'The log could not be read' : 'SSH, last 24 hours'}</span></dd>
	</div>
</dl>

<div class="stack">
	<Card id="first" title="Needs attention" landmark={false}>
		<ul class="todo" role="list">
			{#each lines as l, i (l.text)}
				<li>
					<span class="level"><StatusIcon name={l.icon} /> {l.level}</span>
					<span class="what"><b>{l.text}</b><span class="small">{l.detail}</span></span>
					<button type="button" class={i === 0 ? 'primary' : ''} onclick={() => goto(l.to)}>{l.button}</button>
				</li>
			{/each}
		</ul>
	</Card>
</div>

<Card id="sources" title="When each source was last read" landmark={false}>
	<ul class="sources" role="list">
		<li><span>Ubuntu security list, this server</span>{#if preview.fail}<Badge icon="warn" word="9 days old" />{:else}<span class="when">{vulns.checked}</span>{/if}</li>
		<li><span>Ubuntu security list, web1</span>{#if preview.fail}<Badge symbol="?" word="Unknown" tone="dashed" />{:else}<span class="when">{vulns.checked}</span>{/if}</li>
		<li><span>CISA list of problems used in attacks</span>{#if preview.fail}<Badge icon="warn" word="9 days old" />{:else}<span class="when">Today, 06:00</span>{/if}</li>
		<li><span>End of support dates (endoflife.date)</span>{#if preview.fail}<Badge icon="warn" word="Built-in copy" />{:else}<span class="when">Monday, 06:00</span>{/if}</li>
		<li><span>SSH sign-ins, from the server’s log</span>{#if preview.fail}<Badge symbol="?" word="Unknown" tone="dashed" />{:else}<span class="when">Just now</span>{/if}</li>
		<li><span>Packages of your apps (OSV.dev)</span>{#if checked.length === 0}<Badge symbol="○" word="Off" tone="dashed" />{:else if preview.fail}<Badge icon="warn" word="Not reachable" />{:else}<span class="when">Today, 06:10</span>{/if}</li>
	</ul>
</Card>

<style>
	.todo,
	.sources {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.todo li {
		display: grid;
		grid-template-columns: 5.5rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.25rem 0.75rem;
		padding: 0.75rem 0;
		border-bottom: 1px solid var(--line);
	}
	.todo li:first-child,
	.sources li:first-child {
		padding-top: 0;
	}
	.todo li:last-child,
	.sources li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	.level {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		font-size: 0.8125rem;
		font-weight: 600;
	}
	.sources li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.25rem 1rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.when {
		color: var(--faint);
	}
	@media (max-width: 56.24rem) {
		.todo li {
			grid-template-columns: minmax(0, 1fr);
		}
		.todo button {
			justify-self: start;
		}
	}
</style>
