<script lang="ts">
	// The sub-navigation of Settings: Security, Registries, Builds, HTTPS, Panel address, Backups, Backups and updates. The current page is marked, not just coloured.
	let { current }: { current: 'security' | 'registries' | 'builds' | 'https' | 'panel' | 'backups' | 'maintenance' } = $props();
</script>

<nav class="subnav" aria-label="Settings">
	<ul>
		<li><a href="/settings/security" aria-current={current === 'security' ? 'page' : undefined}>Security</a></li>
		<li><a href="/settings/registries" aria-current={current === 'registries' ? 'page' : undefined}>Registries</a></li>
		<li><a href="/settings/builds" aria-current={current === 'builds' ? 'page' : undefined}>Builds</a></li>
		<li><a href="/settings/https" aria-current={current === 'https' ? 'page' : undefined}>HTTPS</a></li>
		<li><a href="/settings/panel" aria-current={current === 'panel' ? 'page' : undefined}>Panel address</a></li>
		<li><a href="/settings/backups" aria-current={current === 'backups' ? 'page' : undefined}>Backups</a></li>
		<li><a href="/settings/maintenance" aria-current={current === 'maintenance' ? 'page' : undefined}>Backups and updates</a></li>
	</ul>
</nav>

<style>
	.subnav ul {
		display: flex;
		flex-wrap: wrap;
		list-style: none;
		gap: 0.5rem;
		margin: 0 0 1rem;
		padding: 0;
	}
	.subnav a {
		display: inline-flex;
		align-items: center;
		min-height: var(--target);
		padding: 0 0.75rem;
		color: var(--text);
		text-decoration: none;
		border: 1px solid var(--field);
		border-radius: 0.5rem;
		font-weight: 400;
	}
	.subnav a[aria-current='page'] {
		font-weight: 700;
		border-width: 2px;
	}
</style>
