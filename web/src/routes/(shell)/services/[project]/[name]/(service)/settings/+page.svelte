<script lang="ts">
	// The settings are sections of the service's General page (plan 0051 D4); an old address leads to its section.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import { sectionOf } from '../../../../../../../lib/servicesettings';
	import { servicePath } from '../../../../../../../lib/services';

	const ctx = useService();
	onMount(() => void goto(`${servicePath(ctx.service!)}${sectionOf(page.url)}`, { replace: true }));
</script>
