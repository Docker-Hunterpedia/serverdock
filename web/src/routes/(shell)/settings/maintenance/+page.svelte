<script lang="ts">
	// The old "Panel backups and updates" page (plan 0027 D4): its content is now Backups and Updates. A link or a bookmark
	// to /settings/maintenance#updates goes to Updates, any other to Backups. The redirect runs in the browser because the
	// hash is not sent to the server; the same table serves an in-app link (afterNavigate).
	import redirectHash from '../../../../lib/redirect';
	redirectHash();
</script>

<svelte:head>
	<title>Moved · Settings · ServerDock</title>
</svelte:head>
<h1 tabindex="-1">This page has moved</h1>
<p>Backups and Updates are separate pages now. <a href="/settings/backups">Open Backups</a> or <a href="/settings/updates">open Updates</a>.</p>
