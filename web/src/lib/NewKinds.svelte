<script lang="ts">
	// "What do you want to add?": the same tiles on every create page (image, git, Compose, database). They are links, so
	// each way to start has its own address, and the current one says so with aria-current as well as its border.
	import { page } from '$app/state';
	import Icon, { type NavIcon } from './Icon.svelte';
	let { current, project = page.url.searchParams.get('project') ?? '' }: { project?: string; current?: 'image' | 'git' | 'compose' | 'database' | 'static' } = $props();
	const KINDS: { id: string; href: string; title: string; text: string; icon: NavIcon }[] = [
		{ id: 'image', href: '/services/new', title: 'Docker image', text: 'Run a ready image', icon: 'pkg' },
		{ id: 'git', href: '/services/new?from=git', title: 'Git repository', text: 'Build from a Dockerfile', icon: 'wrench' },
		{ id: 'compose', href: '/compose', title: 'Docker Compose', text: 'Several services at once', icon: 'services' },
		{ id: 'database', href: '/databases/new', title: 'Database', text: 'Postgres, MySQL, Redis, MongoDB, ClickHouse', icon: 'databases' },
		{ id: 'static', href: '/services/new?from=static', title: 'Static site', text: 'Ready files, no container', icon: 'globe' }
	];
	/** The project that was open stays chosen on every one of these pages. */
	const to = (href: string) => (project ? `${href}${href.includes('?') ? '&' : '?'}project=${encodeURIComponent(project)}` : href);
</script>

<nav aria-label="What to add" class="kinds">
	<ul role="list">
		{#each KINDS as k (k.id)}
			<li><a href={to(k.href)} aria-current={k.id === current ? 'page' : undefined}><Icon name={k.icon} /><b>{k.title}</b><small>{k.text}</small></a></li>
		{/each}
	</ul>
</nav>

<style>
	.kinds {
		margin: 0 0 1.125rem;
	}
	ul {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 8.5rem), 1fr));
		gap: 0.75rem;
		list-style: none;
		margin: 0;
		padding: 0;
	}
	a {
		display: grid;
		align-content: start;
		gap: 0.125rem;
		height: 100%;
		padding: 0.875rem;
		border: 1px solid var(--line);
		border-radius: 0.75rem;
		background: var(--surface);
		text-decoration: none;
	}
	a:hover {
		border-color: var(--field);
	}
	a[aria-current='page'] {
		border-color: var(--text);
		box-shadow: inset 0 0 0 1px var(--text);
		background: var(--surface-soft);
	}
	b {
		margin-top: 0.375rem;
		font-weight: 600;
	}
	small {
		color: var(--muted);
		font-size: 0.8125rem;
	}
	@media (forced-colors: active) {
		a[aria-current='page'] {
			border-width: 3px;
		}
	}
</style>
