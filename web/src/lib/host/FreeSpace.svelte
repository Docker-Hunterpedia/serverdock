<script lang="ts">
	// Freeing space, used by the menu in the server's head and by the Disk tab.
	import { onDestroy } from 'svelte';
	import { afterRunning } from './run.svelte';
	import HostRun from './HostRun.svelte';
	import { free, freeable, freeSize, freeTotal, readFree, release, type FreeId } from './freespace.svelte';
	import { sizeOf } from './jobs';
	import { onServerPages } from './current.svelte';

	let run: HostRun | undefined = $state();

	/** One item, or all of them when no id is given. */
	export function clean(id?: FreeId) {
		const items = id ? free.items.filter((i) => i.id === id) : freeable();
		if (!items.length) return;
		const one = id ? items[0] : undefined;
		const what = one?.label.toLowerCase() ?? '';
		const names = items.find((i) => i.id === 'containers')?.names ?? [];
		run?.ask({
			title: one ? `Remove ${what} on this server?` : 'Clean up this server?',
			happens: one ? `${one.detail} Size: ${freeSize(one)}.` : `Removes ${items.map((i) => i.label.toLowerCase()).join(', ')}: up to ${sizeOf(freeTotal())}.`,
			lines: [...(one ? [one.effect] : items.map((i) => i.effect)), ...(names.length ? [`Stopped containers: ${names.slice(0, 20).join(', ')}${names.length > 20 ? ` and ${names.length - 20} more` : ''}.`] : [])],
			keeps: 'Volumes, databases and running apps stay as they are.',
			confirm: one ? `Remove ${what}` : 'Clean all of these',
			// Of these only the system logs need a code.
			code: items.some((i) => i.id === 'logs') ? 'recent' : undefined,
			doing: 'Freeing space on this server',
			steps: items.map((i) => ({ label: `Remove ${i.label.toLowerCase()}`, go: () => release(i.id) })),
			done: one ? `The ${what} ${/s$/.test(what) ? 'are' : 'is'} removed.` : 'All of these are removed.',
			failed: one ? undefined : 'Not everything was removed: each line says what happened. Volumes and running apps were not touched.',
			apart: !one,
			onend: () => void (onServerPages() && readFree())
		});
	}
	// A change that was still going when this page opened is read again as it ends.
	onDestroy(afterRunning(() => void readFree()));
</script>

<HostRun bind:this={run} />
