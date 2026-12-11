<script lang="ts">
	import { page } from '$app/state';
	import AuthCard from '../../lib/AuthCard.svelte';
	let { children } = $props();
</script>

<AuthCard wide={page.url.pathname.startsWith('/setup')}>
	{@render children()}
</AuthCard>
