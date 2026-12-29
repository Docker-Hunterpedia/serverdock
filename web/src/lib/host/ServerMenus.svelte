<script lang="ts">
	// The "Server" and "Free space" menus at the right of this server's head.
	import { goto } from '$app/navigation';
	import MenuButton, { type MenuEntry } from '../MenuButton.svelte';
	import { runAction } from '../api';
	import FreeSpace from './FreeSpace.svelte';
	import HostRun from './HostRun.svelte';
	import { canFree, free, freeable, freeSize, freeTotal, readFree } from './freespace.svelte';
	import { sizeOf } from './jobs';
	import { repairServerDock } from './repair';
	import { srv } from './current.svelte';

	const base = '/servers/local';
	let run: HostRun | undefined = $state();
	let space: FreeSpace | undefined = $state();
	const on = $derived(srv.jobs?.state === 'on');
	const busy = $derived(srv.jobs?.busy);

	const restartDock = () =>
		run?.ask({
			title: 'Restart ServerDock on this server?',
			happens: 'The dashboard is away for about 10 seconds.',
			keeps: 'Your apps keep running.',
			warnings: busy ? [busy] : [],
			confirm: 'Restart ServerDock',
			code: 'recent',
			doing: 'Restarting ServerDock',
			steps: [{ label: 'Restart ServerDock and check that it answers', go: () => runAction<{ job: number }>('host.service_control_important', { unit: 'serverdock.service', op: 'restart' }) }],
			done: 'ServerDock is running again.',
			failed: 'Your apps keep running. Its log is under Logs.'
		});

	// Without the server buttons the entry leads to the page that says so and turns them on.
	const need = (e: Exclude<MenuEntry, 'separator'>, sub: string): MenuEntry => (on ? e : { label: e.label, icon: e.icon, hint: 'Off', href: `${base}${sub}` });
	const serverItems = $derived<MenuEntry[]>([
		need({ label: 'Restart ServerDock', icon: 'refresh', onpick: restartDock }, '/services'),
		// reset false: focus stays on the menu, so that on the Updates tab itself the dialog gives it back there.
		{ label: 'Restart server', icon: 'servers', danger: true, onpick: () => void goto(`${base}/updates?restart`, { reset: false }) },
		'separator',
		{ label: 'Check everything', icon: 'shield', href: `${base}/check` },
		need({ label: 'Repair ServerDock', icon: 'wrench', onpick: () => run?.ask(repairServerDock()) }, '/check'),
		'separator',
		{ label: 'View logs', icon: 'list', href: `${base}/logs` },
		{ label: 'Open terminal', icon: 'monitor', href: `${base}/terminal` }
	]);
	const freeItems = $derived<MenuEntry[]>([
		...free.items.map((i): MenuEntry => ({ label: i.label, hint: i.why && i.bytes !== 0 ? 'Not now' : freeSize(i), disabled: !canFree(i), why: i.bytes === undefined ? undefined : i.why || undefined, onpick: () => space?.clean(i.id) })),
		'separator',
		{ label: 'Clean all of these', hint: free.reading ? '…' : `up to ${sizeOf(freeTotal())}`, disabled: free.reading || freeable().length === 0, why: !free.reading && !freeable().length ? 'Nothing can be freed now.' : undefined, onpick: () => space?.clean() }
	]);
</script>

<MenuButton label="Server" icon="servers" items={serverItems} />
<MenuButton label="Free space" icon="disk" items={freeItems} note="Volumes and databases are never removed here." onopen={() => void readFree()} />

<HostRun bind:this={run} />
<FreeSpace bind:this={space} />
