<script lang="ts">
	import Line from '../../../../../lib/Line.svelte';
	// What can be turned on and set on the server (plan 0049 S4 and S6). Every change is a job on the server; the page reads
	// the settings again when it ended, so what shows is what the server says.
	import { afterRunning } from '../../../../../lib/host/run.svelte';
	import { beforeNavigate } from '$app/navigation';
	import { onDestroy, tick } from 'svelte';
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import { actionCall, runAction, type ActionInput, type ActionName } from '../../../../../lib/api';
	import HostRun, { type Run } from '../../../../../lib/host/HostRun.svelte';
	import JobsGate from '../../../../../lib/host/JobsGate.svelte';
	import TerminalSwitch from '../../../../../lib/host/TerminalSwitch.svelte';
	import { DAYS, hourText, readKeys, readSettings, sizeOf, type HostKeys, type HostSettings } from '../../../../../lib/host/jobs';
	import { onServerPages, readOwn, srv } from '../../../../../lib/host/current.svelte';
	import { setUpdates } from '../../../../../lib/host/switches';
	import { loadErrorMessage } from '../../../../../lib/services';
	import { absolute } from '../../../../../lib/time';

	let set: HostSettings | undefined = $state();
	let keys: HostKeys | undefined = $state();
	let error = $state('');
	let keysError = $state('');
	let run: HostRun | undefined = $state();
	let addDialog: Dialog | undefined = $state();
	let ctrl: AbortController | undefined;
	let gone = false;
	onDestroy(() => {
		gone = true;
		ctrl?.abort();
	});

	// What was pasted does not outlive the page: the field itself is emptied too, before the page is taken away.
	beforeNavigate(({ from, to }) => {
		if (from?.url.pathname === to?.url.pathname) return;
		keyText = '';
		if (keyEl) keyEl.value = '';
	});

	let zone = $state('');
	let day = $state('daily');
	let hour = $state(3);
	let restart = $state(false);
	let takeOver = $state(false);
	let swapSize = $state(2);
	let folder = $state('');
	let folderError = $state('');
	let account = $state('');
	let keyName = $state('');
	let keyText = $state('');
	let keyError = $state('');
	let keyEl: HTMLTextAreaElement | undefined = $state();

	async function load() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		await Promise.all([
			readSettings(c.signal).then(
				(s) => {
					if (c !== ctrl) return;
					set = s;
					error = s.read ? '' : 'The server could not be asked for its settings, so they are not shown.';
					zone = s.time_zone;
					day = s.auto_updates.day || 'daily';
					hour = Number.parseInt(s.auto_updates.hour || '3', 10) || 0;
					restart = s.auto_updates.reboot;
					takeOver = false;
				},
				async (e) => c === ctrl && (error = (await loadErrorMessage(e)) ?? '')
			),
			readKeys(c.signal).then(
				(k) => {
					if (c !== ctrl) return;
					keys = k;
					keysError = '';
				},
				async (e) => c === ctrl && (keysError = (await loadErrorMessage(e)) ?? '')
			)
		]);
	}
	const on = $derived(srv.jobs?.state === 'on');
	let first = true;
	$effect(() => {
		if (!on || !first) return;
		first = false;
		void load();
	});
	const ended = () => void Promise.all([gone || load(), onServerPages() && readOwn()]);

	/** One job, asked and followed; the settings are read again when it ended. */
	const change = <N extends ActionName>(r: Omit<Run, 'steps'>, step: string, action: N, input: ActionInput<N> | ((code: string) => ActionInput<N>)) =>
		run?.ask({
			...r,
			steps: [{ label: step, go: (code) => runAction<{ job: number }>(...actionCall(action, typeof input === 'function' ? input(code) : input)) }],
			onend: (ok) => {
				r.onend?.(ok);
				ended();
			}
		});

	const auto = $derived(set?.auto_updates);
	function saveAuto(to: boolean) {
		const when = `${day === 'daily' ? 'every day' : `every ${DAYS[day]}`} at ${hourText(hour)}`;
		change(
			{
				title: to ? 'Set automatic security updates on this server?' : 'Turn automatic security updates off on this server?',
				happens: to ? `The server installs security fixes by itself ${when}${restart ? ', and restarts in that hour when an update needs it' : ''}.` : 'Security fixes wait until you install them.',
				lines: to && auto && !auto.installed ? ['The package unattended-upgrades is installed first.'] : [],
				warnings: [
					...(to && auto?.docker_from_distribution ? ['Docker comes from the distribution here: a security fix of it restarts every app.'] : []),
					...(auto?.by_hand && takeOver ? ['Settings that were made by hand on the server are overridden. Their files are not changed.'] : [])
				],
				confirm: to ? 'Set automatic updates' : 'Turn automatic updates off',
				code: 'recent',
				doing: to ? 'Setting automatic security updates' : 'Turning automatic security updates off',
				done: to ? `The server installs security fixes ${when}.` : 'Automatic security updates are off.'
			},
			'Write the setting and check it',
			'host.autoupdates_set',
			{ on: to, ...(to ? { day, hour, restart } : {}), ...(takeOver ? { take_over: true } : {}) }
		);
	}
	const makeSwap = (e: SubmitEvent) => {
		e.preventDefault();
		change({ title: `Make a ${swapSize} GB swap file on this server?`, happens: `It takes ${swapSize} GB of disk and helps when memory runs short.`, keeps: 'Your apps keep running.', confirm: 'Make swap file', code: 'recent', doing: 'Making the swap file', done: `A ${swapSize} GB swap file is in use, also after a restart.` }, 'Write the file and turn it on', 'host.swap_make', { size_gb: swapSize });
	};
	const removeSwap = () => change({ title: 'Remove the swap file on this server?', happens: 'Its space on the disk is free again. Apps can be stopped sooner when memory runs short.', confirm: 'Remove swap file', code: 'recent', doing: 'Removing the swap file', done: 'The swap file is removed.' }, 'Turn it off and remove it', 'host.swap_remove', {});
	function saveZone(e: SubmitEvent) {
		e.preventDefault();
		change({ title: 'Change the time zone of this server?', happens: `The server’s clock shows ${zone}. Programs that are running may use the old zone until they start again.`, keeps: 'Scheduled tasks and backups of ServerDock keep their own times.', confirm: 'Change time zone', doing: 'Changing the time zone', done: `The time zone is ${zone}.` }, 'Set the zone', 'host.timezone_set', { zone });
	}
	function addFolder(e: SubmitEvent) {
		e.preventDefault();
		const f = folder.trim().replace(/\/+$/, '');
		folderError = !/^\/(mnt|media|srv|backup|data)(\/[\w.-]+)*$/.test(f) || f.split('/').some((p) => p === '..' || p === '.') ? 'Enter a folder below /mnt, /media, /srv, /backup or /data, for example /mnt/backups.' : set?.backup_folders.some((x) => x.path === f) ? 'This folder is already allowed.' : '';
		if (folderError) return void tick().then(() => document.getElementById('folder-path')?.focus());
		change({ title: `Allow ${f} for backups on this server?`, happens: 'ServerDock may read and write files in this folder. It restarts for that, so the dashboard is away for about 10 seconds.', keeps: 'Your apps keep running.', confirm: 'Allow folder', code: 'recent', doing: `Allowing ${f}`, done: `${f} can hold backups.` }, 'Allow the folder and restart ServerDock', 'host.folder_allow', { path: f });
	}
	const removeFolder = (f: string) => change({ title: `Stop using ${f} for backups on this server?`, happens: 'ServerDock may not read or write there any more. Backups that go there fail until another place is chosen. ServerDock restarts for that.', keeps: 'The files in it stay.', confirm: 'Stop using folder', code: 'recent', danger: true, doing: `Removing the permission for ${f}`, done: `ServerDock no longer uses ${f}.` }, 'Take the permission back and restart ServerDock', 'host.folder_remove', { path: f });

	type Row = { account: string; key: HostKeys['accounts'][number]['keys'][number] };
	const rows = $derived<Row[]>((keys?.accounts ?? []).flatMap((a) => a.keys.map((key) => ({ account: a.name, key }))));
	const many = $derived((keys?.accounts.length ?? 0) > 1);
	const nameOf = (k: Row['key']) => k.name || `${k.fingerprint.slice(0, 18)}…`;
	/** Two keys of one user with one name are told apart by their fingerprints. */
	const which = (r: Row) => (rows.some((x) => x !== r && x.account === r.account && nameOf(x.key) === nameOf(r.key)) ? `, fingerprint ${r.key.fingerprint}` : '');
	// A public key that was sent on stays until the server has added it, so that a refusal or a question that was closed
	// does not lose it. Cancel empties it, and so does leaving the page.
	let sentOn = false;
	// One line: what follows on a second one is not taken for the key's name.
	const PUBLIC_KEY = /^(ssh-ed25519|ssh-rsa|ecdsa-sha2-\S+|sk-\S+)[ \t]+([A-Za-z0-9+/=]{20,})(?:[ \t]+(.*))?$/;
	function openAdd() {
		keyError = '';
		sentOn = false;
		account ||= (keys?.accounts.find((a) => a.keys.length) ?? keys?.accounts[0])?.name ?? '';
		addDialog?.open();
	}
	async function addKey(e: SubmitEvent) {
		e.preventDefault();
		const pasted = keyText;
		const text = pasted.trim();
		const m = PUBLIC_KEY.exec(text);
		const inName = /PRIVATE KEY/.test(keyName);
		keyError = inName || /PRIVATE KEY/.test(text) ? 'This is a private key. Never paste it anywhere; paste the .pub file.' : !m ? 'Paste one line of a public key. It starts with ssh-ed25519, ecdsa-sha2 or ssh-rsa.' : '';
		if (keyError) {
			if (inName) keyName = '';
			if (!m || /PRIVATE KEY/.test(text)) keyText = ''; // whatever is not a public key line may be a private one
			await tick();
			return keyEl?.focus();
		}
		const label = (keyName.trim() || m![3] || '').replace(/\s+/g, '-');
		const line = [m![1], m![2], label].filter(Boolean).join(' ');
		const who = account;
		sentOn = true;
		addDialog?.close();
		const root = keys?.accounts.find((a) => a.name === who)?.can_become_root;
		change({ title: `Add an SSH key for ${who} on this server?`, happens: `Whoever holds its private half can sign in as ${who}${root ? ', who can do anything on this server' : ''}.`, confirm: 'Add key', code: 'own', doing: 'Adding the SSH key', done: `The key${label ? ` “${label}”` : ''} is added for ${who}.`, onend: (ok) => ok && keyText === pasted && (keyName = keyText = '') }, 'Add the key and check it', 'host.ssh_key_add', (code) => ({ account: who, key: line, code }));
	}
	const removeKey = (r: Row) => change({ title: `Remove the SSH key “${nameOf(r.key)}” of ${r.account} from this server?`, happens: 'It can no longer be used to sign in.', lines: which(r) ? [`Fingerprint: ${r.key.fingerprint}`] : [], keeps: 'Sessions that are open stay open. When it is the last way in, the server refuses.', confirm: 'Remove key', danger: true, code: 'recent', doing: 'Removing the SSH key', done: 'The key is removed.' }, 'Check that another way in is left, then remove it', 'host.ssh_key_remove', { account: r.account, fingerprint: r.key.fingerprint });
	const UNSURE = 'Who can sign in cannot be said for sure on this server: its SSH settings have rules ServerDock does not read. Keep an open session when you remove a key.';
	// A change that was still going when this page opened is read again as it ends.
	onDestroy(afterRunning(ended));
</script>

<svelte:head><title>Settings · This server · ServerDock</title></svelte:head>

<HostRun bind:this={run} />
<JobsGate>
	<div role="alert">{#if error}<p><StatusIcon name="error" /> {error} <button type="button" onclick={load}>Try again</button></p>{/if}</div>
	{#if set}
		<div class="duo">
			<div>
				<Card id="panel-updates" title="System updates from the dashboard" landmark={false}>
					{#snippet actions()}
						{#if set?.updates === 'on' || set?.updates === 'off'}
							{const to = $derived(set?.updates !== 'on')}
							<button type="button" onclick={() => run?.ask(setUpdates(to, ended))}>Turn {to ? 'on' : 'off'}<span class="sr"> system updates from the dashboard</span></button>
						{/if}
					{/snippet}
					<p class="state">{#if set.updates === 'on'}<Badge icon="ok" word="On" />{:else}<Badge symbol="○" word="Off" tone="dashed" />{/if} <span>Install updates and restart the server with buttons.</span></p>
					{#if set.updates === 'off_console'}<p class="note">It was turned off on the server, so only the server turns it on: <code>sudo serverdock host-updates enable</code></p>
					{:else if set.updates !== 'on' && set.updates !== 'off'}<p class="note">Not available on this server.</p>{/if}
				</Card>

				{#if set.read && auto}
					<Card id="auto" title="Automatic security updates" landmark={false}>
						{#snippet actions()}
							{#if auto?.on && !auto.masked_timers.length}<button type="button" onclick={() => saveAuto(false)} disabled={auto.by_hand && !takeOver}>Turn off<span class="sr"> automatic security updates</span></button>{/if}
						{/snippet}
						<p class="state">{#if auto.on}<Badge icon="ok" word="On" />{:else}<Badge symbol="○" word="Off" tone="dashed" />{/if} <span>{auto.on && !auto.security_only ? 'More than security fixes is installed by itself: the server’s own settings say so.' : 'Only security fixes are installed by themselves.'}</span></p>
						{#if auto.masked_timers.length}
							<p><StatusIcon name="warn" /> The server’s update timers were blocked by hand, so this cannot be turned on. On the server: <code>sudo systemctl unmask {auto.masked_timers.join(' ')}</code></p>
						{:else}
							<form
								onsubmit={(e) => {
									e.preventDefault();
									saveAuto(true);
								}}
							>
								<div class="pair">
									<div class="field"><label for="day">Day</label><select id="day" bind:value={day}>{#each Object.entries(DAYS) as [id, label] (id)}<option value={id}>{label}</option>{/each}</select></div>
									<div class="field"><label for="hour">Hour ({set.time_zone})</label><select id="hour" bind:value={hour}>{#each { length: 24 } as _, h (h)}<option value={h}>{hourText(h)}</option>{/each}</select></div>
								</div>
								<label class="chk"><input type="checkbox" bind:checked={restart} /> Restart in that hour if an update needs it</label>
								{#if auto.by_hand}<label class="chk"><input type="checkbox" bind:checked={takeOver} /> Override what was set by hand on the server</label>{/if}
								<div class="actions">
									<button type="submit" disabled={auto.by_hand && !takeOver}>{auto.on ? 'Save' : 'Turn on'}<span class="sr"> automatic security updates</span></button>
								</div>
							</form>
						{/if}
					</Card>

					<Card id="swap" title="Swap file" landmark={false}>
						<p class="state">
							{#if set.swap.active}<Badge icon="ok" word="In use" /> <span>{sizeOf(set.swap.size_bytes)} on the disk.</span>
							{:else if set.swap.leftover}<Badge icon="warn" word="Not in use" /> <span>A file of {sizeOf(set.swap.size_bytes)} is left on the disk.</span>
							{:else}<Badge symbol="○" word="None" tone="dashed" /> <span>Disk space that helps when memory runs short.</span>{/if}
						</p>
						{#if set.swap.other.length}<p class="note">The server has swap of its own as well: {set.swap.other.map((o) => `${o.path} (${sizeOf(o.size_bytes)})`).join(', ')}. ServerDock leaves it alone.</p>{/if}
						{#if set.swap.active || set.swap.leftover}<button type="button" onclick={removeSwap}>Remove swap file</button>
						{:else if set.swap.supported}
							<form onsubmit={makeSwap}>
								<div class="field"><label for="size">Size</label><select id="size" bind:value={swapSize}><option value={1}>1 GB</option><option value={2}>2 GB</option><option value={4}>4 GB</option></select></div>
								<p class="hint">Memory: {sizeOf(set.swap.memory_bytes)}. Free on the disk: {sizeOf(set.swap.free_bytes)}.</p>
								<button type="submit">Make swap file</button>
							</form>
						{:else}<p class="note">The file system of this server cannot hold a swap file.</p>{/if}
					</Card>
				{/if}
			</div>
			{#if set.read}
				<div>
					<Card id="term" title="Terminal on the server" landmark={false}>
						{#snippet actions()}
							{#if set?.terminal.state === 'on'}<TerminalSwitch id="user" on account={set.terminal.account} onchange={ended} />{/if}
						{/snippet}
						<p class="state">{#if set.terminal.state === 'on'}<Badge icon="warn" word="On" />{:else}<Badge symbol="○" word="Off" tone="dashed" />{/if} <span>{set.terminal.state === 'on' && set.terminal.account ? `It runs as ${set.terminal.account}. ` : ''}Whoever takes over the dashboard can use it.</span></p>
						{#if set.terminal.state === 'off_console'}<p class="note">It was turned off on the server, so only the server turns it on: <code>sudo serverdock host-shell enable --user NAME</code></p>
						{:else if set.terminal.state !== 'on'}<TerminalSwitch id="user" on={false} account={set.terminal.account} accounts={keys?.accounts ?? []} why={keysError ? 'The Linux users could not be read, so the terminal cannot be turned on here now.' : keys ? '' : 'Reading the Linux users…'} onchange={ended} />{/if}
					</Card>

					<Card id="zone" title="Time zone" landmark={false}>
						<form onsubmit={saveZone}>
							<div class="field"><label for="tz">Zone of the server’s clock</label><select id="tz" bind:value={zone}>{#each set.time_zones.includes(set.time_zone) ? set.time_zones : [set.time_zone, ...set.time_zones] as z (z)}<option>{z}</option>{/each}</select></div>
							<button type="submit" disabled={zone === set.time_zone}>Change time zone</button>
						</form>
					</Card>

					<Card id="folder" title="Backup folders on this server" landmark={false}>
						{#if set.backup_folders.length}
							<ul class="folders" role="list">
								{#each set.backup_folders as f (f.path)}
									<li><span><code>{f.path}</code>{#if f.problem}<span class="small"><StatusIcon name="warn" /> {f.problem}</span>{/if}</span><button type="button" onclick={() => removeFolder(f.path)}>Remove<span class="sr"> {f.path}</span></button></li>
								{/each}
							</ul>
						{/if}
						<form onsubmit={addFolder} novalidate>
							<Field id="folder-path" label={set.backup_folders.length ? 'Another folder' : 'Folder'} bind:value={folder} error={folderError} hint="Below /mnt, /media, /srv, /backup or /data, for example /mnt/backups. A disk is mounted before its folder is allowed." />
							<button type="submit">Allow folder</button>
						</form>
					</Card>
				</div>
			{/if}

			<Card id="keys" title="SSH keys" wide landmark={false}>
				{#snippet actions()}{#if keys?.ssh.changeable && keys.accounts.length}<button type="button" class="primary" onclick={openAdd}>Add key</button>{/if}{/snippet}
				{#if keysError}<p role="alert"><StatusIcon name="error" /> {keysError}</p>{/if}
				{#if keys}
					{#if keys.ssh.pubkey_off}<p><StatusIcon name="warn" /> SSH on this server does not accept keys.</p>{/if}
					{#if !keys.ssh.changeable}<p class="note">Keys are only shown: SSH on this server is set up so that ServerDock cannot change them safely.</p>{/if}
					{#each keys.accounts.filter((a) => a.problem) as a (a.name)}<p><StatusIcon name="warn" /> {a.problem === 'permissions' ? `SSH ignores the keys of ${a.name}: a folder or file above them can be written by others.` : `The key file of ${a.name} could not be read safely.`}</p>{/each}
					<ResponsiveTable
						caption="SSH keys"
						hideCaption
						cardsWhenTight
						columns={[
							{ key: 'name', label: 'Name' },
							...(many ? [{ key: 'account', label: 'User', phone: 'row' }] : []),
							{ key: 'type', label: 'Type', phone: 'row' },
							{ key: 'print', label: 'Fingerprint', phone: 'detail' },
							{ key: 'used', label: 'Last used', phone: 'row' },
							{ key: 'act', label: 'Actions', phone: 'actions' }
						]}
						{rows}
						rowKey={(r) => `${r.account} ${r.key.fingerprint}`}
						rowLabel={(r) => `${nameOf(r.key)} of ${r.account}${which(r)}`}
						empty="No key is set."
					>
						{#snippet phone(r)}
							<Line
								about="{nameOf(r.key)} of {r.account}{which(r)}"
								menu={keys?.ssh.changeable && r.key.removable ? [{ label: 'Remove', danger: true, onpick: () => removeKey(r) }] : []}
								facts={[many && r.account, r.key.type, r.key.last_used ? `last used ${absolute(r.key.last_used)}` : 'last use not known', r.key.restricted && 'with restrictions', !(keys?.ssh.changeable && r.key.removable) && 'only on the server']}
							>
								{#snippet name()}{nameOf(r.key)}{/snippet}
								{#snippet note()}<code>{r.key.fingerprint}</code>{/snippet}
							</Line>
						{/snippet}
						{#snippet cell(r, key)}
							{#if key === 'name'}<b>{nameOf(r.key)}</b>{#if r.key.restricted}<span class="small">With restrictions</span>{/if}
							{:else if key === 'account'}{r.account}
							{:else if key === 'type'}<span class="nw">{r.key.type}</span>
							{:else if key === 'print'}<code>{r.key.fingerprint}</code>
							{:else if key === 'used'}<span>{r.key.last_used ? absolute(r.key.last_used) : 'Not known'}</span>
							{:else if keys?.ssh.changeable && r.key.removable}<button type="button" onclick={() => removeKey(r)}>Remove<span class="sr"> {nameOf(r.key)} of {r.account}{which(r)}</span></button>
							{:else}<span class="note">Only on the server</span>{/if}
						{/snippet}
					</ResponsiveTable>
					<p class="hint">{keys.ssh.password_login === 'on' ? 'Password sign-in is on as well.' : keys.ssh.password_login === 'off' ? 'Password sign-in is off, so the last key cannot be removed.' : 'Whether password sign-in is on is not known.'}{keys.ssh.unsure.length ? ` ${UNSURE}` : ''}</p>
				{:else if !keysError}<p class="note">Reading the keys…</p>{/if}
			</Card>
		</div>
	{:else if !error}<p class="note">Reading the settings…</p>{/if}
</JobsGate>

<Dialog bind:this={addDialog} title="Add an SSH key" onclose={() => !sentOn && (keyName = keyText = '')}>
	<form onsubmit={addKey} novalidate>
		<div class="field"><label for="key-account">Linux user it signs in as</label><select id="key-account" bind:value={account}>{#each keys?.accounts ?? [] as a (a.name)}<option>{a.name}</option>{/each}</select></div>
		<Field id="key-name" label="Name (optional)" bind:value={keyName} hint="It is written after the key. Left empty, the key keeps its own." />
		<div class="field">
			<label for="key-text">Public key</label>
			<textarea id="key-text" rows="4" bind:value={keyText} bind:this={keyEl} spellcheck="false" autocomplete="off" aria-describedby="key-hint{keyError ? ' key-error' : ''}" aria-invalid={keyError ? 'true' : undefined}></textarea>
			<p class="hint" id="key-hint">The public half, never the private one.</p>
		</div>
		<div role="alert">{#if keyError}<p class="error" id="key-error"><StatusIcon name="error" /> {keyError}</p>{/if}</div>
		<div class="actions">
			<button type="button" onclick={() => addDialog?.close()}>Cancel</button>
			<button type="submit" class="primary">Continue</button>
		</div>
	</form>
</Dialog>

<style>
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
	.folders li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem 1rem;
		padding: 0.375rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	.folders .small {
		display: block;
	}
	/* The path wraps, the word on the button never does. */
	.folders button {
		flex: none;
		overflow-wrap: normal;
	}
</style>
