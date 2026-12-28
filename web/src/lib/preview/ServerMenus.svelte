<script lang="ts">
	// The "Server" and "Free space" menus at the right of a server's head.
	import { goto } from '$app/navigation';
	import MenuButton, { type MenuEntry } from '../MenuButton.svelte';
	import FreeSpace from './FreeSpace.svelte';
	import RiskDialog from './RiskDialog.svelte';
	import RunDialog from './RunDialog.svelte';
	import { free, freeTotal, sizeOf } from './disk.svelte';
	import { settings } from './settings.svelte';
	import { serverPath } from '../servers';

	let { name }: { name: string } = $props();
	const server = $derived(name === 'local' ? 'this server' : name);
	const base = $derived(serverPath(name));
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let space: FreeSpace | undefined = $state();

	async function restartDock() {
		const local = name === 'local';
		const ok = await risk?.ask({
			title: `Restart ServerDock on ${server}?`,
			happens: local ? 'The dashboard is away for about 10 seconds.' : `The ServerDock agent on ${name} restarts. Its status is unknown for a few seconds.`,
			keeps: 'Your apps keep running.',
			confirm: 'Restart ServerDock'
		});
		if (!ok) return;
		job?.run({
			title: `Restarting ServerDock on ${server}`,
			steps: ['Stopping ServerDock', 'Starting it again', 'Checking that it answers'],
			done: 'ServerDock is running again.',
			failed: 'ServerDock did not come back in time. Your apps keep running; check its log.'
		});
	}
	async function restartServer() {
		const ok = await risk?.ask({
			title: `Restart ${server}?`,
			happens: 'Every app on it stops for 1 to 3 minutes, then starts again.',
			keeps: 'No file, volume or database is changed.',
			confirm: `Restart ${server}`,
			danger: true
		});
		if (!ok) return;
		job?.run({
			title: `Restarting ${server}`,
			steps: ['Stopping apps cleanly', 'Restarting the server', 'Waiting for it to answer', 'Checking the apps'],
			done: 'The server restarted and every app is running.',
			failed: 'The server has not answered for 10 minutes, so its state is unknown. Open your provider’s console.'
		});
	}
	async function repair() {
		const ok = await risk?.ask({
			title: `Repair ServerDock on ${server}?`,
			happens: 'ServerDock compares its files with the signed release and puts back what changed, then restarts.',
			keeps: 'Your apps, their data and your settings stay.',
			confirm: 'Repair ServerDock'
		});
		if (!ok) return;
		job?.run({
			title: `Repairing ServerDock on ${server}`,
			steps: ['Downloading the signed release', 'Checking the signature', 'Comparing files', 'Restarting ServerDock'],
			done: '2 changed files were put back.',
			failed: 'The repair did not finish. No file was changed.'
		});
	}

	const serverItems = $derived<MenuEntry[]>([
		{ label: 'Restart ServerDock', icon: 'refresh', onpick: restartDock },
		{ label: 'Restart server', icon: 'servers', danger: true, onpick: restartServer },
		'separator',
		{ label: 'Check everything', icon: 'shield', href: `${base}/check` },
		{ label: 'Repair ServerDock', icon: 'wrench', onpick: repair },
		'separator',
		{ label: 'View logs', icon: 'list', href: `${base}/logs` },
		{ label: 'Open terminal', icon: 'monitor', hint: settings.terminalOn ? undefined : 'Off', href: `${base}/terminal` }
	]);
	const freeItems = $derived<MenuEntry[]>([
		...free.items.map((i): MenuEntry => ({ label: i.label, hint: sizeOf(i.mb), disabled: i.mb === 0, onpick: () => void space?.clean(i.id) })),
		'separator',
		{ label: 'Clean all of these', hint: sizeOf(freeTotal()), disabled: freeTotal() === 0, onpick: () => void space?.clean() }
	]);
</script>

<MenuButton label="Server" icon="servers" items={serverItems} />
<MenuButton label="Free space" icon="disk" items={freeItems} note="Volumes and databases are never removed here." />

<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />
<FreeSpace bind:this={space} {server} />
