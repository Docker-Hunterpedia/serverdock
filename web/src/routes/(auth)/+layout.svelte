<script lang="ts">
	import { page } from '$app/state';
	import AuthCard from '../../lib/AuthCard.svelte';
	let { children } = $props();
</script>

<AuthCard wide={/^\/(setup|join|reset)/.test(page.url.pathname)}>
	{@render children()}
</AuthCard>
