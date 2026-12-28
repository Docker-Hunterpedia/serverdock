<script lang="ts">
	// PREVIEW (phase 3, C3): who can sign in over SSH.
	import Badge from '../../../../../lib/Badge.svelte';
	import Card from '../../../../../lib/Card.svelte';
	import Dialog from '../../../../../lib/Dialog.svelte';
	import Field from '../../../../../lib/Field.svelte';
	import ResponsiveTable from '../../../../../lib/ResponsiveTable.svelte';
	import StatusIcon from '../../../../../lib/StatusIcon.svelte';
	import RiskDialog from '../../../../../lib/preview/RiskDialog.svelte';
	import RunDialog from '../../../../../lib/preview/RunDialog.svelte';
	import { preview } from '../../../../../lib/preview/flags.svelte';
	import { settings, type SshKey } from '../../../../../lib/preview/settings.svelte';
	import { apply, back, keep, ssh, type Blocker } from '../../../../../lib/preview/security/ssh.svelte';

	let risk: RiskDialog | undefined = $state();
	let job: RunDialog | undefined = $state();
	let addDialog: Dialog | undefined = $state();
	let keyName = $state('');
	let keyText = $state('');
	let keyError = $state('');
	let choice = $state<Blocker>(ssh.blocker);
	const waiting = $derived(!!ssh.waiting);
	const noKey = $derived(settings.keys.length === 0);
	const lastKey = $derived(settings.keys.length === 1 && !settings.passwordSignIn);

	const UNDO = 'If you do not press Keep within 60 seconds, the change goes back by itself.';
	const PROVE = 'Your browser cannot prove that SSH still works. If you use SSH, sign in with a key in a second window before you press Keep.';

	function timed(title: string, happens: string, change: () => void, revert: () => void) {
		job?.run({
			title,
			steps: ['Saving the old SSH settings', 'Writing the new settings', 'Reloading SSH'],
			done: 'Applied. Close this and press Keep, or it goes back by itself.',
			failed: 'SSH refused the new settings, so nothing changed.',
			onDone: () => apply(happens, change, revert)
		});
	}

	async function passwords() {
		if (waiting) return;
		const to = !settings.passwordSignIn;
		if (!to && noKey) return;
		const ok = await risk?.ask(
			to
				? { title: 'Allow passwords for SSH again?', happens: 'Anyone who guesses a password can sign in.', keeps: UNDO, confirm: 'Allow passwords', danger: true }
				: { title: 'Turn password sign-in off?', happens: `From then on only these keys can sign in over SSH. ${PROVE}`, keeps: UNDO, lines: settings.keys.map((k) => `${k.name}  (${k.type}, last used: ${k.used.toLowerCase()})`), confirm: 'Turn password sign-in off' }
		);
		if (!ok) return;
		timed(to ? 'Allowing passwords' : 'Turning password sign-in off', to ? 'Passwords are allowed again.' : 'Password sign-in is off.', () => (settings.passwordSignIn = to), () => (settings.passwordSignIn = !to));
	}
	async function root() {
		if (waiting) return;
		const to = !ssh.root;
		const ok = await risk?.ask({ title: to ? 'Allow root to sign in with a key?' : 'Turn root sign-in off?', happens: to ? 'A key holder can sign in as root, which controls the whole server.' : `Nobody can sign in as root over SSH. Sign in as ${settings.terminalUser} and use sudo. ${PROVE}`, keeps: UNDO, confirm: to ? 'Allow root sign-in' : 'Turn root sign-in off' });
		if (!ok) return;
		timed(to ? 'Allowing root sign-in' : 'Turning root sign-in off', to ? 'Root can sign in with a key.' : 'Root sign-in is off.', () => (ssh.root = to), () => (ssh.root = !to));
	}

	async function removeKey(k: SshKey) {
		if (waiting || lastKey) return;
		const ok = await risk?.ask({ title: `Remove the SSH key “${k.name}”?`, happens: 'It can no longer be used to sign in.', keeps: 'Sessions that are open stay open.', confirm: 'Remove key', danger: true });
		if (!ok) return;
		job?.run({ title: `Removing the key “${k.name}”`, steps: ['Changing the key file', 'Checking the result'], done: `The key “${k.name}” is removed.`, failed: 'The server refused, so the key is still there.', onDone: () => (settings.keys = settings.keys.filter((x) => x !== k)) });
	}
	function openAdd() {
		keyName = keyText = keyError = '';
		addDialog?.open();
	}
	async function addKey(e: SubmitEvent) {
		e.preventDefault();
		const m = /^(ssh-ed25519|ssh-rsa|ecdsa-\S+)\s+\S{20,}/.exec(keyText.trim());
		const name = keyName.trim();
		keyError = !name ? 'Enter a name for the key.' : settings.keys.some((k) => k.name === name) ? 'A key with this name exists.' : !m ? 'Paste a public key; it starts with ssh-ed25519 or ssh-rsa.' : '';
		if (keyError) return;
		const type = m![1] === 'ssh-ed25519' ? 'ed25519' : m![1] === 'ssh-rsa' ? 'RSA' : 'ECDSA';
		addDialog?.close();
		const ok = await risk?.ask({ title: `Add the SSH key “${name}”?`, happens: `Whoever holds its private half can sign in as ${settings.terminalUser}.`, confirm: 'Add key' });
		if (!ok) return;
		job?.run({ title: `Adding the key “${name}”`, steps: ['Changing the key file', 'Checking the result'], done: `The key “${name}” is added.`, failed: 'The server refused, so the key was not added.', onDone: () => settings.keys.push({ name, type, print: 'SHA256:nQ7rT2yB5mK9vL1xC4dF8gH0jP3sW6zA', used: 'Never' }) });
	}

	async function blocking(e: SubmitEvent) {
		e.preventDefault();
		const to = choice;
		if (to === ssh.blocker) return;
		const label = to === 'crowdsec' ? 'CrowdSec' : 'fail2ban';
		const off = to === 'none';
		const ok = await risk?.ask({
			title: off ? 'Stop blocking addresses?' : `Install ${label}?`,
			happens: off ? 'Addresses that fail again and again are no longer blocked.' : `${label} blocks an address for a while after repeated failed sign-ins. It needs ${to === 'crowdsec' ? 'at least 100 MB' : 'about 40 MB'} of memory, all the time.`,
			keeps: off ? undefined : 'SSH settings and keys are not changed. Your own address is not blocked.',
			confirm: off ? 'Stop blocking' : `Install ${label}`
		});
		if (!ok) return;
		job?.run({
			title: off ? 'Stopping the blocking' : `Installing ${label}`,
			steps: off ? ['Removing the blocks', 'Stopping the program'] : ['Checking free memory', 'Installing', 'Starting', 'Checking that it reads the log'],
			done: off ? 'Nothing is blocked now.' : `${label} is running.`,
			failed: off ? 'It did not stop, so blocking is still on.' : `${label} could not be started, so no address is blocked.`,
			onDone: () => (ssh.blocker = to)
		});
	}
</script>

<svelte:head><title>SSH protection · ServerDock</title></svelte:head>

{#if waiting}
	<div class="keep" role="group" aria-label="Keep this change">
		<div>
			<p><StatusIcon name="warn" /> <b>{ssh.waiting} Keep it?</b> <span>It goes back by itself in <span class="clock">{ssh.left} s</span></span></p>
			<p class="prove">{PROVE}</p>
		</div>
		<div class="btns">
			<button type="button" class="primary" onclick={keep}>Keep</button>
			<button type="button" onclick={() => back()}>Go back</button>
		</div>
	</div>
{/if}
<p class="said" role="status">{#if ssh.said}<StatusIcon name="info" /> {ssh.said}{/if}</p>

<p class="note">For this server. Whoever can sign in over SSH can change everything on it.</p>

<div class="duo">
	<Card id="pw" title="Password sign-in" landmark={false}>
		<p class="state">
			{#if settings.passwordSignIn}<Badge icon="warn" word="On" /> <span>Passwords work, so they can be guessed.</span>
			{:else}<Badge icon="ok" word="Off" /> <span>Only keys can sign in.</span>{/if}
		</p>
		<button type="button" class={settings.passwordSignIn && !waiting && !noKey ? 'primary' : ''} onclick={passwords} aria-disabled={waiting || (settings.passwordSignIn && noKey) ? 'true' : undefined} aria-describedby={settings.passwordSignIn && noKey ? 'no-key' : undefined}>
			{settings.passwordSignIn ? 'Turn password sign-in off' : 'Allow passwords again'}
		</button>
		{#if settings.passwordSignIn && noKey}<p class="hint" id="no-key">Add a key first. Without one, nobody could sign in.</p>{/if}
	</Card>

	<Card id="root" title="Root sign-in" landmark={false}>
		<p class="state">
			{#if ssh.root}<Badge icon="warn" word="Key only" /> <span>Root can sign in with a key, not a password.</span>
			{:else}<Badge icon="ok" word="Off" /> <span>Nobody signs in as root over SSH.</span>{/if}
		</p>
		<button type="button" onclick={root} aria-disabled={waiting ? 'true' : undefined}>{ssh.root ? 'Turn root sign-in off' : 'Allow root with a key'}</button>
	</Card>
</div>

<div class="stack">
	<Card id="keys" title="Keys that can sign in" landmark={false}>
		{#snippet actions()}<button type="button" onclick={openAdd}>Add key</button>{/snippet}
		<ResponsiveTable
			caption="Keys that can sign in"
			hideCaption
			cardsWhenTight
			columns={[
				{ key: 'name', label: 'Name' },
				{ key: 'type', label: 'Type' },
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
				{:else if key === 'type'}{k.type}
				{:else if key === 'used'}{preview.fail ? 'Unknown' : k.used}
				{:else}<button type="button" onclick={() => removeKey(k)} aria-disabled={lastKey || waiting ? 'true' : undefined} aria-describedby={lastKey ? 'last-key' : undefined}>Remove<span class="sr"> {k.name}</span></button>{/if}
			{/snippet}
		</ResponsiveTable>
		{#if lastKey}<p class="hint" id="last-key">The last key cannot be removed while password sign-in is off: nobody could sign in any more.</p>{/if}
	</Card>
</div>

<div class="duo">
	<Card id="failed" title="Failed sign-ins, last 24 hours" landmark={false}>
		{#if preview.fail}
			<p class="unknown-note"><Badge symbol="?" word="Unknown" tone="dashed" /> The server’s log could not be read. This does not mean there were none.</p>
		{:else}
			<p class="total"><b>214</b> attempts that did not get in. This is normal for a server on the internet.</p>
			<ul class="top" role="list" aria-label="Addresses with the most failures">
				<li><code>203.0.113.77</code><span>96</span></li>
				<li><code>198.51.100.231</code><span>61</span></li>
				<li><code>2001:db8::5c</code><span>22</span></li>
			</ul>
		{/if}
	</Card>

	<Card id="block" title="Block addresses that keep failing" landmark={false}>
		<p class="state">
			{#if ssh.blocker === 'none'}<Badge symbol="○" word="Off" tone="dashed" /> <span>Optional. With passwords off, guessing cannot succeed anyway.</span>
			{:else}<Badge icon="ok" word="On" /> <span>{ssh.blocker === 'crowdsec' ? 'CrowdSec' : 'fail2ban'} is running.</span>{/if}
		</p>
		<form onsubmit={blocking}>
			<fieldset>
				<legend class="sr">Program that blocks addresses</legend>
				<label class="radio"><input type="radio" bind:group={choice} value="none" /> <span>Do not block</span></label>
				<label class="radio"><input type="radio" bind:group={choice} value="fail2ban" /> <span>fail2ban <span class="small">Needs about 40 MB of memory</span></span></label>
				<label class="radio"><input type="radio" bind:group={choice} value="crowdsec" /> <span>CrowdSec <span class="small">Needs at least 100 MB of memory</span></span></label>
			</fieldset>
			<button type="submit">Save</button>
		</form>
	</Card>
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
			<button type="submit" class="primary">Add key</button>
		</div>
	</form>
</Dialog>
<RiskDialog bind:this={risk} />
<RunDialog bind:this={job} />

<style>
	.keep {
		position: sticky;
		top: calc(var(--bar-height) + 0.5rem);
		z-index: 6;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.keep > div:first-child {
		flex: 1 1 20rem;
	}
	.keep p {
		margin: 0;
	}
	.prove {
		color: var(--muted);
	}
	.clock {
		font-weight: 700;
		font-variant-numeric: tabular-nums;
	}
	.btns {
		display: flex;
		gap: 0.5rem;
	}
	.said {
		margin: 0;
	}
	.said:not(:empty) {
		margin: 0 0 1rem;
		font-weight: 600;
	}
	.state {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.625rem;
		margin: 0 0 0.875rem;
	}
	.total b {
		font-size: 1.375rem;
		font-weight: 600;
		margin-right: 0.25rem;
	}
	.top {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.top li {
		display: flex;
		justify-content: space-between;
		gap: 1rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
	}
	.top li:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}
	fieldset {
		margin: 0 0 0.875rem;
		padding: 0;
		border: 0;
	}
	.radio {
		display: flex;
		align-items: center;
		gap: 0.625rem;
		min-height: var(--target);
		padding: 0.25rem 0;
	}
	.radio input {
		width: 1.125rem;
		height: 1.125rem;
		margin: 0;
		accent-color: var(--text);
	}
</style>
