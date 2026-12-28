<script lang="ts">
	// PREVIEW (phase 3, S5): what can be turned on and set on one server.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog, { type Risk } from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { USERS, ZONES, settings, type SshKey } from '../../../../../lib/preview/settings.svelte';

	const name = $derived(page.params.name ?? 'local');
	const local = $derived(name === 'local');
	const server = $derived(local ? 'this server' : name);
	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let addDialog: Dialog | undefined = $state();

	let user = $state(settings.terminalUser);
	let zone = $state(settings.zone);
	let day = $state(settings.autoDay);
	let hour = $state(settings.autoHour);
	let restart = $state(settings.autoRestart);
	let swapSize = $state(2);
	let folder = $state('');
	let folderError = $state('');
	let keyName = $state('');
	let keyText = $state('');
	let keyError = $state('');
	let said = $state('');

	const lastKey = $derived(settings.keys.length === 1 && !settings.passwordSignIn);

	/** Asks, runs the mock job, and applies the change when it worked. */
	async function change(r: Risk, done: string, apply: () => void, steps = ['Asking the server', 'Checking the result']) {
		if (!(await risk?.ask(r))) return;
		job?.run({ title: r.title.replace('?', ''), steps, done, failed: 'The server refused the change, so nothing changed.', onDone: apply });
	}
	const onOff = (on: boolean) => (on ? 'off' : 'on');

	const panelUpdates = () => {
		const to = !settings.panelUpdates;
		void change(
			{ title: `Turn system updates from the dashboard ${to ? 'on' : 'off'} on ${server}?`, happens: to ? 'Administrators can install system updates and restart the server from here.' : 'The Updates tab only shows what is waiting.', confirm: `Turn updates ${to ? 'on' : 'off'}` },
			`System updates from the dashboard are ${to ? 'on' : 'off'}.`,
			() => (settings.panelUpdates = to)
		);
	};
	const autoPower = () => {
		const to = !settings.autoUpdates;
		void change(
			{ title: `Turn automatic security updates ${to ? 'on' : 'off'} on ${server}?`, happens: to ? 'The server installs security fixes by itself at the time you set.' : 'Security fixes wait until you install them.', confirm: `Turn automatic updates ${to ? 'on' : 'off'}` },
			`Automatic security updates are ${to ? 'on' : 'off'}.`,
			() => (settings.autoUpdates = to)
		);
	};
	function saveAuto(e: SubmitEvent) {
		e.preventDefault();
		settings.autoDay = day;
		settings.autoHour = hour;
		settings.autoRestart = restart;
		said = `Saved: ${day === 'Every day' ? 'every day' : `every ${day}`} at ${hour} ${settings.zone}.`;
	}
	const terminal = () => {
		const to = !settings.terminalOn;
		void change(
			{ title: `Turn the terminal ${to ? 'on' : 'off'} on ${server}?`, happens: to ? `Administrators get a command line as the user ${user}. Whoever takes over the dashboard can use it.` : 'Open terminals close now.', confirm: `Turn terminal ${to ? 'on' : 'off'}`, danger: to },
			`The terminal is ${to ? 'on' : 'off'}.`,
			() => {
				settings.terminalOn = to;
				settings.terminalUser = user;
			}
		);
	};
	function saveZone(e: SubmitEvent) {
		e.preventDefault();
		const to = zone;
		void change({ title: `Change the time zone of ${server}?`, happens: `The server’s clock shows ${to}; scheduled tasks follow it.`, confirm: 'Change time zone', code: false }, `The time zone is ${to}.`, () => (settings.zone = to));
	}
	const makeSwap = (e: SubmitEvent) => {
		e.preventDefault();
		const gb = swapSize;
		void change({ title: `Make a ${gb} GB swap file on ${server}?`, happens: `It takes ${gb} GB of disk and helps when memory runs short.`, confirm: 'Make swap file' }, `A ${gb} GB swap file is in use.`, () => (settings.swap = gb), ['Writing the file', 'Turning it on', 'Keeping it after a restart']);
	};
	const removeSwap = () => void change({ title: `Remove the swap file on ${server}?`, happens: 'Apps can be stopped sooner when memory runs short.', confirm: 'Remove swap file' }, 'The swap file is removed.', () => (settings.swap = 0));
	function addFolder(e: SubmitEvent) {
		e.preventDefault();
		const f = folder.trim();
		folderError = !f.startsWith('/') || f === '/' ? 'Enter a full folder path, for example /mnt/backups.' : settings.folders.includes(f) ? 'This folder is already allowed.' : '';
		if (folderError) return;
		void change({ title: `Allow ${f} for backups on ${server}?`, happens: 'ServerDock may read and write files in this folder.', confirm: 'Allow folder' }, `${f} can hold backups.`, () => {
			settings.folders.push(f);
			folder = '';
		});
	}
	function openAdd() {
		keyName = keyText = keyError = '';
		addDialog?.open();
	}
	async function addKey(e: SubmitEvent) {
		e.preventDefault();
		const m = /^(ssh-ed25519|ssh-rsa|ecdsa-\S+)\s+\S{20,}/.exec(keyText.trim());
		keyError = !keyName.trim() ? 'Enter a name for the key.' : !m ? 'Paste a public key; it starts with ssh-ed25519 or ssh-rsa.' : '';
		if (keyError) return;
		const n = keyName.trim();
		const type = m![1] === 'ssh-ed25519' ? 'ed25519' : m![1] === 'ssh-rsa' ? 'RSA' : 'ECDSA';
		addDialog?.close();
		void change({ title: `Add the SSH key “${n}” to ${server}?`, happens: `Whoever holds its private half can sign in as ${settings.terminalUser}.`, confirm: 'Add key' }, `The key “${n}” is added.`, () => settings.keys.push({ name: n, type, print: 'SHA256:nQ7rT2yB5mK9vL1xC4dF8gH0jP3sW6zA', used: 'Never' }));
	}
	const removeKey = (k: SshKey) =>
		void change({ title: `Remove the SSH key “${k.name}” from ${server}?`, happens: 'It can no longer be used to sign in.', keeps: 'Sessions that are open stay open.', confirm: 'Remove key', danger: true }, `The key “${k.name}” is removed.`, () => (settings.keys = settings.keys.filter((x) => x !== k)));
	async function removeServer() {
		const ok = await risk?.ask({ title: `Remove ${name} from ServerDock?`, happens: 'ServerDock stops managing it and forgets its settings.', keeps: 'Its apps, volumes and files stay on the server and keep running.', typed: name, confirm: `Remove ${name}`, danger: true });
		if (!ok) return;
		job?.run({ title: `Removing ${name}`, steps: ['Closing the connection', 'Forgetting the server'], done: `${name} is removed. In this preview it stays in the list.`, failed: 'It was not removed.', onDone: () => void goto('/servers') });
	}
</script>

<svelte:head><title>Settings · {server} · ServerDock</title></svelte:head>

<p class="said" role="status">{#if said}<StatusIcon name="ok" /> {said}{/if}</p>

<div class="duo">
	<div>
	<Card id="panel-updates" title="System updates from the dashboard" landmark={false}>
		<p class="state">{#if settings.panelUpdates}<Badge icon="ok" word="On" />{:else}<Badge symbol="○" word="Off" tone="dashed" />{/if} <span>Install updates and restart the server with buttons.</span></p>
		<button type="button" onclick={panelUpdates}>Turn {onOff(settings.panelUpdates)}<span class="sr"> system updates from the dashboard</span></button>
	</Card>

	<Card id="auto" title="Automatic security updates" landmark={false}>
		<p class="state">{#if settings.autoUpdates}<Badge icon="ok" word="On" />{:else}<Badge symbol="○" word="Off" tone="dashed" />{/if} <span>Only security fixes are installed by themselves.</span></p>
		{#if settings.autoUpdates}
			<form onsubmit={saveAuto}>
				<div class="pair">
					<div class="field"><label for="day">Day</label><select id="day" bind:value={day}>{#each ['Every day', 'Monday', 'Saturday', 'Sunday'] as d (d)}<option>{d}</option>{/each}</select></div>
					<div class="field"><label for="hour">Hour ({settings.zone})</label><select id="hour" bind:value={hour}>{#each ['01:00', '03:00', '05:00', '23:00'] as h (h)}<option>{h}</option>{/each}</select></div>
				</div>
				<label class="chk"><input type="checkbox" bind:checked={restart} /> Restart in that hour if an update needs it</label>
				<div class="actions">
					<button type="submit">Save</button>
					<button type="button" onclick={autoPower}>Turn off<span class="sr"> automatic security updates</span></button>
				</div>
			</form>
		{:else}
			<button type="button" onclick={autoPower}>Turn on<span class="sr"> automatic security updates</span></button>
		{/if}
	</Card>

	<Card id="swap" title="Swap file" landmark={false}>
		<p class="state">{#if settings.swap}<Badge icon="ok" word="In use" /> <span>{settings.swap} GB on the disk.</span>{:else}<Badge symbol="○" word="None" tone="dashed" /> <span>Disk space that helps when memory runs short.</span>{/if}</p>
		{#if settings.swap}
			<button type="button" onclick={removeSwap}>Remove swap file</button>
		{:else}
			<form onsubmit={makeSwap}>
				<div class="field"><label for="size">Size</label><select id="size" bind:value={swapSize}><option value={1}>1 GB</option><option value={2}>2 GB</option><option value={4}>4 GB</option></select></div>
				<button type="submit">Make swap file</button>
			</form>
		{/if}
	</Card>
	</div>
	<div>
	<Card id="term" title="Terminal on the server" landmark={false}>
		<p class="state">{#if settings.terminalOn}<Badge icon="warn" word="On" />{:else}<Badge symbol="○" word="Off" tone="dashed" />{/if} <span>Whoever takes over the dashboard can use it.</span></p>
		<div class="field"><label for="user">Linux user it runs as</label><select id="user" bind:value={user} disabled={settings.terminalOn}>{#each USERS as u (u)}<option>{u}</option>{/each}</select></div>
		<button type="button" onclick={terminal}>Turn {onOff(settings.terminalOn)}<span class="sr"> the terminal</span></button>
	</Card>

	<Card id="zone" title="Time zone" landmark={false}>
		<form onsubmit={saveZone}>
			<div class="field"><label for="tz">Zone of the server’s clock</label><select id="tz" bind:value={zone}>{#each ZONES as z (z)}<option>{z}</option>{/each}</select></div>
			<button type="submit">Change time zone</button>
		</form>
	</Card>

	<Card id="folder" title="Backup folder on this server" landmark={false}>
		<ul class="folders" role="list">{#each settings.folders as f (f)}<li><code>{f}</code></li>{/each}</ul>
		<form onsubmit={addFolder} novalidate>
			<Field id="folder-path" label="Another folder" bind:value={folder} error={folderError} hint="A full path, for example /mnt/backups." />
			<button type="submit">Allow folder</button>
		</form>
	</Card>
	</div>

	<Card id="keys" title="SSH keys" wide landmark={false}>
		{#snippet actions()}<button type="button" class="primary" onclick={openAdd}>Add key</button>{/snippet}
		<ResponsiveTable
			caption="SSH keys"
			hideCaption
			cardsWhenTight
			columns={[
				{ key: 'name', label: 'Name' },
				{ key: 'type', label: 'Type' },
				{ key: 'print', label: 'Fingerprint' },
				{ key: 'used', label: 'Last used' },
				{ key: 'act', label: 'Actions' }
			]}
			rows={settings.keys}
			rowKey={(k) => k.name}
			rowLabel={(k) => k.name}
			empty="No key is set."
		>
			{#snippet cell(k, key)}
				{#if key === 'name'}<b>{k.name}</b>
				{:else if key === 'type'}<span class="nw">{k.type}</span>
				{:else if key === 'print'}<code>{k.print}</code>
				{:else if key === 'used'}<span class="nw">{k.used}</span>
				{:else}<div class="end"><button type="button" onclick={() => !lastKey && removeKey(k)} aria-disabled={lastKey ? 'true' : undefined} aria-describedby={lastKey ? 'last-key' : undefined}>Remove<span class="sr"> {k.name}</span></button></div>{/if}
			{/snippet}
		</ResponsiveTable>
		{#if lastKey}<p class="hint" id="last-key">The last key cannot be removed while password sign-in is off.</p>{/if}
	</Card>

	{#if !local}
		<div class="wide remove">
			<Card id="remove" title="Remove server" landmark={false}>
				<div class="textrow">
					<p class="note">Takes {name} out of ServerDock; its apps keep running.</p>
					<button type="button" class="danger-confirm" onclick={removeServer}>Remove server</button>
				</div>
			</Card>
		</div>
	{/if}
</div>

<Dialog bind:this={addDialog} title="Add an SSH key">
	<form onsubmit={addKey} novalidate>
		<Field id="key-name" label="Name" bind:value={keyName} />
		<div class="field">
			<label for="key-text">Public key</label>
			<textarea id="key-text" rows="4" bind:value={keyText} spellcheck="false" aria-describedby="key-hint"></textarea>
			<p class="hint" id="key-hint">The public half, never the private one.</p>
		</div>
		{#if keyError}<p class="error" role="alert">{keyError}</p>{/if}
		<div class="actions">
			<button type="button" onclick={() => addDialog?.close()}>Cancel</button>
			<button type="submit" class="primary">Continue</button>
		</div>
	</form>
</Dialog>
<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.said {
		margin: 0;
	}
	.said:not(:empty) {
		margin: 0 0 1rem;
		font-weight: 600;
	}
	.state {
		display: flex;
		align-items: baseline;
		gap: 0.625rem;
		margin: 0 0 0.875rem;
	}
	.pair {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 10rem), 1fr));
		gap: 0 1rem;
	}
	select,
	textarea {
		max-width: 100%;
	}
	.folders {
		margin: 0 0 0.875rem;
		padding: 0;
		list-style: none;
	}
	.end {
		display: flex;
		justify-content: flex-end;
	}
	.remove > :global(.panel) {
		border-color: var(--red);
	}
	.remove .note {
		margin: 0;
	}
</style>
