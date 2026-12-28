<script lang="ts">
	// Freeing space, used by the menu in the server's head and by the Disk tab.
	import RiskDialog from './RiskDialog.svelte';
	import RunDialog from './RunDialog.svelte';
	import { free, freeTotal, item, sizeOf } from './disk.svelte';

	let { server }: { server: string } = $props();
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();

	/** One item, or all of them when no id is given. */
	export async function clean(id?: string) {
		const one = id ? item(id) : undefined;
		const mb = one ? one.mb : freeTotal();
		const what = one ? one.label.toLowerCase() : 'all of these';
		const ok = await risk?.ask({
			title: one ? `Remove ${what} on ${server}?` : `Clean up ${server}?`,
			happens: one ? `${sizeOf(mb)} is freed. ${one.effect}` : `${sizeOf(mb)} is freed: unused images, build cache, stopped containers, old system logs and the package cache.`,
			keeps: 'Volumes, databases and running apps stay as they are.',
			confirm: one ? `Remove ${what}` : `Free ${sizeOf(mb)}`,
			code: false
		});
		if (!ok) return;
		job?.run({
			title: `Freeing space on ${server}`,
			steps: one ? ['Checking what is unused', `Removing ${what}`, 'Reading the disk again'] : ['Checking what is unused', 'Removing images and build cache', 'Removing containers, logs and packages', 'Reading the disk again'],
			done: `Freed ${sizeOf(mb)}.`,
			failed: 'The cleanup stopped part way. Some space was freed; volumes and running apps were not touched.',
			onDone: () => free.items.forEach((i) => (!one || i.id === one.id) && (i.mb = 0))
		});
	}
</script>

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />
