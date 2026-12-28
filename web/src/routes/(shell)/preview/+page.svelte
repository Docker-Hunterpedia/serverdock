<script lang="ts">
	// PREVIEW (phase 3): every preview screen, by part.
	import Card from '../../../lib/Card.svelte';
	import PageHeading from '../../../lib/PageHeading.svelte';
	import GuideLink from '../../../lib/preview/GuideLink.svelte';
	import PreviewNote from '../../../lib/preview/PreviewNote.svelte';
	import { update } from '../../../lib/preview/update.svelte';

	type Screen = { id: string; title: string; text: string; href?: string; links?: [string, string][] };
	const PARTS: { name: string; screens: Screen[] }[] = [
		{
			name: 'Everywhere',
			screens: [{ id: 'U1', title: 'Update ServerDock', text: 'The Update button in the top bar, or in the menu on a phone.' }]
		},
		{
			name: 'No SSH and guides',
			screens: [
				{ id: 'S1', title: 'Server page', text: 'Tabs, the Server and Free space menus, and what needs attention.', href: '/servers/local', links: [['Other server', '/servers/web1']] },
				{ id: 'S2', title: 'Services', text: 'Start, stop and restart system services.', href: '/servers/local/services' },
				{ id: 'S3', title: 'Logs', text: 'Read, follow and download the server’s logs.', href: '/servers/local/logs' },
				{ id: 'S4', title: 'Check everything', text: 'What is wrong, with a Fix button and the two repairs.', href: '/servers/local/check' },
				{ id: 'S5', title: 'Server settings', text: 'Updates, terminal, SSH keys, time zone, swap and more.', href: '/servers/local/settings', links: [['With Remove server', '/servers/web1/settings']] },
				{ id: 'S5', title: 'Firewall', text: 'What the internet can reach, with a change that undoes itself.', href: '/servers/local/firewall' },
				{ id: 'S5', title: 'System updates', text: 'Install updates, restart and repair.', href: '/servers/local/updates' },
				{ id: 'S5', title: 'Disk', text: 'What fills the disk and what can be freed.', href: '/servers/local/disk' },
				{ id: 'S5', title: 'Terminal', text: 'Off until you turn it on.', href: '/servers/local/terminal' },
				{ id: 'S6', title: 'Restore ServerDock', text: 'Try a backup first, restore it, and go back.', href: '/settings/backups/restore' },
				{ id: 'S7', title: 'Risky action dialog', text: 'Seen on Restart server in the Server menu.', href: '/servers/local' },
				{ id: 'S8', title: 'Guide link', text: 'At the top of every new page.' },
				{ id: 'S9', title: 'Failed deploy', text: 'Why it failed, the fix, and a question for your AI.', href: '/preview/failed-deploy' }
			]
		},
		{
			name: 'New project page',
			screens: [
				{ id: 'C1', title: 'Canvas', text: 'Services as cards you can move, with their connections and networks.', href: '/preview/project' },
				{ id: 'C2', title: 'Grid', text: 'The same services as a list of cards, with search and filters.', href: '/preview/project/grid' },
				{ id: 'C3', title: 'Service page', text: 'Sections, a filter for settings, and what can reach it.', href: '/preview/project/service?name=api' },
				{ id: 'C4', title: 'Shared variables', text: 'Values that several services use.', href: '/preview/project/variables' },
				{ id: 'C5', title: 'Previews', text: 'A copy for each pull request.', href: '/preview/project/previews' },
				{ id: 'C6', title: 'Project settings', text: 'Environments, people and the delete zone.', href: '/preview/project/settings' },
				{ id: 'N1', title: 'Networks', text: 'Who can reach whom, own networks and shared ones.', href: '/preview/project/networks', links: [['All on the server', '/preview/project/docker-networks']] }
			]
		},
		{
			name: 'Import from Dokploy or Coolify',
			screens: [
				{ id: 'I1', title: 'Start', text: 'Where from, and to this server or a new one.', href: '/preview/import' },
				{ id: 'I2', title: 'Check', text: 'What was found, by name, and what can move.', href: '/preview/import/check' },
				{ id: 'I3', title: 'Choose', text: 'What to move, and what needs your answer.', href: '/preview/import/choose' },
				{ id: 'I4', title: 'Copy and test', text: 'Start each app beside the old one.', href: '/preview/import/copy' },
				{ id: 'I5', title: 'Switch', text: 'Move the domains one app at a time, with a way back.', href: '/preview/import/switch' },
				{ id: 'I6', title: 'Finish', text: 'Hand over the ports and clean up.', href: '/preview/import/finish', links: [['Banner while moving', '/preview/import/banner']] }
			]
		},
		{
			name: 'Security',
			screens: [
				{ id: 'P0', title: 'Overview', text: 'What needs attention first, each with the way to fix it.', href: '/preview/security' },
				{ id: 'P1', title: 'Vulnerabilities', text: 'Known problems in system packages, the ones used in attacks first.', href: '/preview/security/vulnerabilities' },
				{ id: 'P2', title: 'End of support', text: 'What no longer gets security fixes, and when.', href: '/preview/security/end-of-support' },
				{ id: 'P4', title: 'SSH protection', text: 'Keys only, failed sign-ins, and a change that undoes itself.', href: '/preview/security/ssh' },
				{ id: 'P5', title: 'App dependencies', text: 'Unsafe packages inside your apps, off until you turn it on.', href: '/preview/security/dependencies' }
			]
		},
		{
			name: 'Many servers',
			screens: [
				{ id: 'M1', title: 'Update several servers', text: 'One first, then a few at a time. It stops at the first failure.', href: '/preview/fleet/updates' },
				{ id: 'M2', title: 'Uptime checks', text: 'Know when a website stops answering.', href: '/preview/fleet/uptime' },
				{ id: 'M3', title: 'Status pages', text: 'Private, or public on your own domain.', href: '/preview/fleet/status', links: [['The public page', '/preview-status']] },
				{ id: 'M4', title: 'Copy to staging', text: 'A project with its data, and care for real secrets.', href: '/preview/fleet/staging' },
				{ id: 'M5', title: 'Database health', text: 'Connections, slow queries and memory.', href: '/preview/fleet/databases' }
			]
		}
	];
</script>

<svelte:head><title>Phase 3 preview · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<PageHeading>Phase 3 preview</PageHeading>
		<p class="sub">Click through each screen, then approve it or say what to change.</p>
	</div>
	<div class="actions">
		<button type="button" onclick={() => location.reload()}>Start over</button>
		<GuideLink />
	</div>
</div>
<PreviewNote failure={false} />

{#each PARTS as part (part.name)}
	<div class="stack">
		<Card id="part-{part.name}" title={part.name} landmark={false}>
			<ul class="list" role="list">
				{#each part.screens as s (s.title)}
					<li>
						<code>{s.id}</code>
						<span class="what">{#if s.href}<a href={s.href}>{s.title}</a>{:else}<b>{s.title}</b>{/if}<span class="small">{s.text}{#if s.id === 'U1' && !update.available}{' '}The update is done; press Start over to see it again.{/if}</span></span>
						{#if s.links}<span class="more">{#each s.links as [label, href] (href)}<a {href}>{label}</a>{/each}</span>{/if}
					</li>
				{/each}
			</ul>
		</Card>
	</div>
{/each}

<style>
	.list {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.list li {
		display: grid;
		grid-template-columns: 2rem minmax(0, 1fr) auto;
		align-items: center;
		gap: 0.875rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.list li:first-child {
		padding-top: 0;
	}
	.list li:last-child {
		padding-bottom: 0;
		border-bottom: 0;
	}
	code {
		color: var(--faint);
	}
	.what a {
		display: inline-flex;
		align-items: center;
		min-height: 1.75rem;
		font-weight: 600;
	}
	.what .small {
		display: block;
	}
	.more a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		font-size: 0.8125rem;
	}
</style>
