<script lang="ts">
	// ShieldDock > SSH protection (plan 0060): who can sign in to this server over SSH. A change is a job on the server, and
	// goes back by itself unless it is kept within 3 minutes. What shows is what the server says.
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, tick } from 'svelte';
	import { ApiError, actionCall, giveUpAfter, runAction, signedOutReason, type ActionInput, type ActionName } from '../../../../lib/api';
	import Badge from '../../../../lib/Badge.svelte';
	import Card from '../../../../lib/Card.svelte';
	import GuideLink from '../../../../lib/GuideLink.svelte';
	import CopyCommand from '../../../../lib/host/CopyCommand.svelte';
	import HostRun from '../../../../lib/host/HostRun.svelte';
	import JobsGate from '../../../../lib/host/JobsGate.svelte';
	import { readJobs, srv } from '../../../../lib/host/current.svelte';
	import { readKeys, type HostKeys } from '../../../../lib/host/jobs';
	import PageHeading from '../../../../lib/PageHeading.svelte';
	import ShieldTabs from '../../../../lib/ShieldTabs.svelte';
	import StatusIcon from '../../../../lib/StatusIcon.svelte';
	import { loadErrorMessage, mutationMessage } from '../../../../lib/services';
	import { docUrl } from '../../../../lib/site';
	import type { components } from '../../../../lib/api-types';

	type Wait = components['schemas']['HostSshWaitOutput'];
	type SignIns = components['schemas']['HostSshSigninsOutput'];

	const RESET = 'sudo serverdock ssh reset';
	const BY_HAND = 'sudo rm /etc/ssh/sshd_config.d/00-serverdock.conf && sudo systemctl try-reload-or-restart ssh';
	const NO_ANSWER = 'ServerDock is not answering. Whether the change was kept is not known. If it was not, it goes back by itself.';
	const TIME_OVER = 'The time is over. Waiting for the server to say what happened.';
	const READ_MS = 5000;
	const ACT_MS = 10_000;

	let keys: HostKeys | undefined = $state();
	let wait: Wait | undefined = $state();
	let signIns: SignIns | undefined = $state();
	let keysError = $state('');
	let signInsFailed = $state(false);
	let error = $state('');
	let said = $state('');
	let announced = $state('');
	let ticked = $state(false);
	let busy = $state(false);
	let run: HostRun | undefined = $state();
	let barEl: HTMLElement | undefined = $state();
	let ctrl: AbortController | undefined;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let gone = false;
	/** When the seconds that are left were read, by this browser's clock. */
	let readAt = 0;
	let left = $state(0);
	let signInsAt = 0;
	/** The last read of the change that waits had no answer. */
	let lost = $state(false);
	/** Until then a change is expected: the job that made it just ended. */
	let expectUntil = 0;
	/** The sign-in that was announced. */
	let heardSignIn = '';

	async function loadKeys() {
		ctrl?.abort();
		const c = (ctrl = new AbortController());
		try {
			const k = await readKeys(AbortSignal.any([c.signal, giveUpAfter(30_000)]));
			if (c !== ctrl) return;
			keys = k;
			keysError = '';
		} catch (e) {
			if (c === ctrl) keysError = (await loadErrorMessage(e)) ?? '';
		}
	}
	async function loadSignIns() {
		signInsAt = Date.now();
		try {
			signIns = await runAction<SignIns>('host.ssh_signins', {}, giveUpAfter(READ_MS));
			signInsFailed = false;
			const seen = signIns.proof;
			if (wait?.change && seen && heardSignIn !== `${seen.account} ${seen.at}`) {
				heardSignIn = `${seen.account} ${seen.at}`;
				announced = `A new sign-in was seen: account ${seen.account}, from ${seen.address}.`;
			}
		} catch {
			signInsFailed = true;
		}
	}
	const clockWords = (s: number) => `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
	const remaining = (w: Wait) => Math.max(0, (w.change?.seconds_left ?? 0) - Math.floor((Date.now() - readAt) / 1000));

	/** Reads the change that waits, from files on the server; root is not asked. */
	async function loadWait() {
		let w: Wait;
		try {
			w = await runAction<Wait>('host.ssh_wait', {}, giveUpAfter(READ_MS));
		} catch {
			lost = true; // the countdown goes on; the next look may work
			return;
		}
		lost = false;
		const before = wait?.change;
		wait = w;
		readAt = Date.now();
		if (w.change && w.change.id !== before?.id) {
			ticked = false;
			said = error = '';
			left = remaining(w);
			announced = `A change of SSH waits. It goes back by itself in ${clockWords(left)} unless you keep it.`;
			// A sign-in from before this change says nothing about it.
			if (signIns) signIns.proof = signIns.other = undefined;
			void loadSignIns();
		}
		if (before && !w.change) {
			announced = '';
			await Promise.all([loadKeys(), loadSignIns()]);
			// "The old settings are back" only when the files say so and nothing is noticed.
			said =
				w.last_id === before.id && w.last_kept
					? 'The change is kept.'
					: (w.password !== before.password || w.root !== before.root) && !keys?.protection.notice
						? 'The change was not kept. The old settings are back.'
						: 'The wait is over. See the settings below.';
		}
	}
	async function poll() {
		if (gone) return;
		if (srv.jobs?.state === 'on') {
			await loadWait();
			if (wait?.change && Date.now() - signInsAt >= 5000) await loadSignIns();
		}
		if (!gone) timer = setTimeout(poll, wait?.change || Date.now() < expectUntil ? 2000 : 10_000);
	}
	// The countdown is shown every second and announced when it passes a mark.
	const clock = setInterval(() => {
		if (!wait?.change) return;
		const s = remaining(wait);
		if (s === left) return;
		const mark = [10, 30, 60].find((m) => left > m && s <= m);
		if (s === 0) announced = TIME_OVER;
		else if (mark) announced = `${s} seconds left to keep the change.`;
		left = s;
	}, 500);

	const on = $derived(srv.jobs?.state === 'on');
	let first = true;
	$effect(() => {
		if (!on || !first) return;
		first = false;
		void Promise.all([loadKeys(), loadSignIns(), loadWait()]).then(() => {
			clearTimeout(timer);
			timer = setTimeout(poll, 2000);
		});
	});
	onMount(() => void readJobs());
	onDestroy(() => {
		gone = true;
		ctrl?.abort();
		clearTimeout(timer);
		clearInterval(clock);
	});

	const p = $derived(keys?.protection);
	const change = $derived(wait?.change ?? undefined);
	const passwordLogin = $derived(keys?.ssh.accepts_passwords);
	const stateProblem = $derived(
		p?.state === 'foreign'
			? 'The file 00-serverdock.conf on the server was not written by ServerDock, so it is left as it is and nothing can be changed here.'
			: p?.state === 'console_off'
				? 'SSH protection was reset at the server, so only the server allows it again: sudo serverdock ssh enable'
				: p?.state === 'unknown'
					? 'The server’s record of a change cannot be read, so nothing can be changed here.'
					: ''
	);
	const NOTICES: Record<string, string> = {
		restore_failed: 'The old SSH settings could not be put back or loaded. Sign in through your provider’s console if SSH does not answer.',
		not_loaded: 'The old settings are saved, but SSH did not load them.',
		not_answering: 'SSH does not answer after the last change went back.'
	};
	const unread = $derived((keys?.accounts ?? []).some((a) => a.problem === 'unreadable'));
	const withKeys = $derived((keys?.accounts ?? []).filter((a) => a.keys.length));
	const keyName = (account: string, fp: string) => keys?.accounts.find((a) => a.name === account)?.keys.find((k) => k.fingerprint === fp)?.name || `${fp.slice(0, 18)}…`;
	const day = (ms: number) => new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'long' }).format(new Date(ms));
	const OTHER_SERVER = 'Another SSH server runs on this server. ServerDock does not change it, and it may still take passwords.';

	/** What a person reads before a stricter setting: who passed the check, and who loses a way in (plan 0060 D2). */
	function checked(who: { account: string; fingerprints: string[] }[], lead: string, sudo = false): string[] {
		const since = signIns?.known && signIns.password_since ? day(signIns.password_since * 1000) : '';
		return [
			lead,
			...who.map((w) => `${w.account}: ${w.fingerprints.map((f) => keyName(w.account, f)).join(', ')}`),
			'Check that one of these keys is on your computer.',
			...(sudo ? ['ServerDock checks the rule that lets this account use sudo, not your password for it.'] : []),
			!since
				? 'The server’s log could not be read, so ServerDock cannot say who signs in with a password.'
				: signIns!.password_accounts.length
					? `Signed in with a password since ${since}: ${signIns!.password_accounts.join(', ')}. A password that is refused no longer lets them in.`
					: `Nobody has signed in with a password since ${since}, as far back as the log goes.`,
			...(keys?.ssh.other_server ? [OTHER_SERVER] : [])
		];
	}
	/** The accounts a person can sign in with to test, from the check of the settings. */
	const testers = $derived(p?.provers.password_off ?? []);
	const waitWords = (w: { password: string; root: string }) =>
		`${w.password === 'off' ? 'Password sign-in off' : 'Password sign-in as the server sets it'}, ${w.root === 'off' ? 'root sign-in off' : w.root === 'keys' ? 'root with a key only' : 'root as the server sets it'}.`;

	const when = (ms: number) => new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit' }).format(new Date(ms));
	const call = <N extends ActionName>(name: N, input: ActionInput<N>) => runAction<{ job: number }>(...actionCall(name, input));

	/** Asks for one change; the job then applies it and the Keep bar follows. */
	async function ask(to: { password: 'off' | 'own'; root: 'keys' | 'off' | 'own' }, title: string, happens: string, confirm: string, lines: string[] = []) {
		if (!p) return;
		said = error = '';
		const stricter = (to.password === 'off' && p.password !== 'off') || (to.root === 'off' && p.root !== 'off') || (to.root === 'keys' && p.root === 'own');
		const seen = p.seen;
		await run?.ask({
			title,
			happens,
			lines: [...lines, stricter ? 'If you do not press Keep within 3 minutes, the change goes back by itself.' : 'It is applied at once.'],
			keeps: 'Sessions that are open stay open. Keys are not changed.',
			command: { say: 'Keep this for your provider’s console, in case you are locked out:', text: RESET },
			confirm,
			code: 'recent',
			doing: 'Changing the SSH settings',
			steps: [{ label: 'Save the old settings, write the new ones and check them', go: () => call('host.ssh_set', { ...to, seen }) }],
			done: stricter ? 'Applied. Close this and press Keep, or it goes back by itself.' : 'Applied.',
			onend: async (worked) => {
				if (worked && stricter) expectUntil = Date.now() + 70_000;
				await Promise.all([loadKeys(), loadWait()]);
				clearTimeout(timer);
				timer = setTimeout(poll, 2000);
				if (wait?.change) {
					// The bar is behind the open question, and its button may be gone.
					run?.close();
					await tick();
					requestAnimationFrame(() => barEl?.focus());
				}
			}
		});
	}

	async function answer(what: 'keep' | 'back') {
		if (!change || busy) return;
		error = said = '';
		busy = true;
		const id = change.id;
		try {
			await (what === 'keep'
				? runAction(...actionCall('host.ssh_keep', { id, proof: signIns?.proof ? 'signin' : 'tick' }, giveUpAfter(ACT_MS)))
				: runAction(...actionCall('host.ssh_back', { id }, giveUpAfter(ACT_MS))));
		} catch (e) {
			if (!(e instanceof ApiError)) throw e;
			if (e.status === 401) return void (await goto(`/signed-out?reason=${signedOutReason(e.code)}`));
			error = e.code === 'network' ? `No answer, so it is not known whether the change ${what === 'keep' ? 'was kept' : 'went back'}.` : mutationMessage(e);
		} finally {
			busy = false;
		}
		await loadWait();
	}
	/** Why Keep is not possible yet; "" when it is. */
	const whyNotKeep = $derived(left === 0 ? TIME_OVER : !signIns?.proof && !ticked ? 'Keep works after a new sign-in is seen, or after you tick the box.' : '');
</script>

<svelte:head><title>SSH protection · ShieldDock · ServerDock</title></svelte:head>

<div class="head">
	<div>
		<p class="eyebrow"><a href="/shield">ShieldDock</a></p>
		<PageHeading>SSH protection</PageHeading>
		<p class="sub">For this server. Whoever can sign in over SSH can change everything on it.</p>
	</div>
	<div class="actions"><GuideLink href={docUrl('guides/ssh-protection/')} about="SSH protection" /></div>
</div>
<ShieldTabs />

<HostRun bind:this={run} />
<JobsGate>
	<div class="sr" role="status" data-testid="ssh-countdown-said">{announced}</div>
	<p class="said" role="status">{#if said}<StatusIcon name="info" /> {said}{/if}</p>
	<div role="alert">
		{#if error}<p><StatusIcon name="error" /> {error}</p>{/if}
		{#if keysError}<p><StatusIcon name="error" /> {keysError} <button type="button" onclick={loadKeys}>Try again</button></p>{/if}
	</div>

	{#if change}
		<div class="keep" role="group" aria-labelledby="keep-title" tabindex="-1" bind:this={barEl} data-testid="ssh-keep">
			<p><StatusIcon name="warn" /> <b id="keep-title">{change.unfinished ? 'A change of SSH is not finished.' : 'Keep this change?'}</b> {waitWords(change)} It goes back by itself in <span class="clock">{clockWords(left)}</span>.</p>
			{#if lost}<p role="alert"><StatusIcon name="error" /> {NO_ANSWER}</p>{/if}
			{#if change.unfinished}
				<p>If it does not finish, it goes back by itself.</p>
			{:else if !wait?.mine}
				<p>Another session made this change. Only it can keep it. You can press Go back.</p>
			{:else}
				<p>Your browser cannot prove that SSH still works. Test it first:</p>
				<ol>
					<li>Keep your open terminal open.</li>
					<li>
						Open a new terminal window on your computer (not a browser window) and connect. Put your server’s address in place of <code>&lt;server address&gt;</code>.
						{#each testers as t (t.account)}<CopyCommand say={`Connect as ${t.account}:`} text={`ssh ${t.account}@<server address>`} />{:else}<CopyCommand say="Connect with your account:" text={'ssh <account>@<server address>'} />{/each}
					</li>
					<li>If you get in without a password, come back here and press Keep. If not, press Go back.</li>
				</ol>
				{#if signIns?.proof}
					<p><StatusIcon name="info" /> A sign-in with a key was seen at {when(signIns.proof.at / 1000)}, account {signIns.proof.account}, from {signIns.proof.address}. Was that you? If it was not you, press Go back.</p>
				{:else}
					<p class="note">No new sign-in with a key has been seen yet.</p>
					{#if signIns?.other}<p class="note">A sign-in of {signIns.other.account} from {signIns.other.address} was seen. It does not count: {signIns.other_from_here ? 'it came from this server or one of its containers, not from your computer.' : 'that account cannot act as root with a key that was checked.'}</p>{/if}
					<label class="chk"><input type="checkbox" bind:checked={ticked} /> Keep without testing: I did not test SSH. If it does not work, I can get in through my provider’s console (the screen your provider gives to reach the server without SSH).</label>
				{/if}
				{#if whyNotKeep}<p class="hint" id="keep-why">{whyNotKeep}</p>{/if}
			{/if}
			<div class="actions">
				{#if !change.unfinished && wait?.mine}<button type="button" class={whyNotKeep ? '' : 'primary'} aria-disabled={whyNotKeep || busy ? 'true' : undefined} aria-describedby={whyNotKeep ? 'keep-why' : undefined} onclick={() => !whyNotKeep && answer('keep')}>Keep</button>{/if}
				<button type="button" aria-disabled={busy ? 'true' : undefined} onclick={() => answer('back')}>Go back</button>
			</div>
		</div>
	{/if}

	{#if p && keys}
		{#if p.notice}
			<div class="notice">
				<p><StatusIcon name="warn" /> {NOTICES[p.notice] ?? 'The last change did not end well.'}</p>
				<CopyCommand say="On the server:" text={p.notice === 'not_loaded' ? 'sudo systemctl try-reload-or-restart ssh' : RESET} />
			</div>
		{/if}
		{#if stateProblem}<p><StatusIcon name="warn" /> {stateProblem}</p>{/if}

		{const ready = $derived(p.state === 'ready')}
		<div class="duo">
			<Card id="pw" title="Password sign-in" landmark={false}>
				<p class="state">
					{#if passwordLogin === 'on'}<Badge icon="warn" word="On" /> <span>Passwords work, so they can be guessed.</span>
					{:else if passwordLogin === 'off'}<Badge icon="ok" word="Off" /> <span>SSH takes no password from anyone, only keys.</span>
					{:else}<Badge symbol="?" word="Unknown" tone="dashed" /> <span>ServerDock cannot tell whether passwords work here.</span>{/if}
				</p>
				{#if keys.ssh.other_server}<p class="hint">{OTHER_SERVER}</p>{/if}
				{#if p.password === 'off'}
					<button type="button" aria-disabled={ready ? undefined : 'true'} onclick={() => ready && ask({ password: 'own', root: p!.root as 'keys' | 'off' | 'own' }, 'Use the server’s own password setting again?', `ServerDock takes its line away. The server’s own setting then counts; it is now: ${p!.own_password}.`, 'Use the server’s setting')}>Use the server’s own setting <span class="small">(now: {p.own_password})</span></button>
				{:else}
					<button type="button" aria-disabled={!ready || p.refusals.password_off ? 'true' : undefined} aria-describedby={p.refusals.password_off ? 'pw-why' : undefined} onclick={() => ready && !p!.refusals.password_off && ask({ password: 'off', root: p!.root as 'keys' | 'off' | 'own' }, 'Turn password sign-in off?', 'From then on only keys can sign in over SSH, also by keyboard-interactive.', 'Turn password sign-in off', checked(p!.provers.password_off, 'These keys can still sign in:'))}>Turn password sign-in off</button>
					{#if p.refusals.password_off}<p class="hint" id="pw-why">{p.refusals.password_off}</p>{/if}
				{/if}
			</Card>

			<Card id="root" title="Root sign-in" landmark={false}>
				<p class="state">
					{#if p.root_now === 'no'}<Badge icon="ok" word="Off" /> <span>Nobody signs in as root over SSH.</span>
					{:else if p.root_now === 'keys'}<Badge icon="ok" word="Key only" /> <span>Root can sign in with a key, not a password.</span>
					{:else if p.root_now === 'forced'}<Badge icon="ok" word="Commands only" /> <span>Root signs in with a key, for set commands only.</span>
					{:else if p.root_now === 'yes'}<Badge icon="warn" word="On" /> <span>Root can sign in, also with a password if passwords work.</span>
					{:else}<Badge symbol="?" word="Unknown" tone="dashed" /> <span>ServerDock cannot tell how root signs in here.</span>{/if}
				</p>
				<div class="btns">
					{#if p.root !== 'keys' && p.root !== 'off'}
						<button type="button" aria-disabled={!ready || p.refusals.root_keys ? 'true' : undefined} aria-describedby={p.refusals.root_keys ? 'root-keys-why' : undefined} onclick={() => ready && !p!.refusals.root_keys && ask({ password: p!.password as 'off' | 'own', root: 'keys' }, 'Allow root with a key only?', 'Root cannot sign in with a password any more.', 'Allow root with a key only', checked(p!.provers.root_keys, 'These keys can still sign in:'))}>Root with a key only</button>
					{/if}
					{#if p.root !== 'off'}
						<button type="button" aria-disabled={!ready || p.refusals.root_off ? 'true' : undefined} aria-describedby={p.refusals.root_off ? 'root-off-why' : undefined} onclick={() => ready && !p!.refusals.root_off && ask({ password: p!.password as 'off' | 'own', root: 'off' }, 'Turn root sign-in off?', 'Nobody can sign in as root over SSH. Sign in with another account and use sudo.', 'Turn root sign-in off', checked(p!.provers.root_off, 'Sign in afterwards with one of these and use sudo:', true))}>Turn root sign-in off</button>
					{/if}
					{#if p.root !== 'own'}
						<button type="button" aria-disabled={ready ? undefined : 'true'} onclick={() => ready && ask({ password: p!.password as 'off' | 'own', root: 'own' }, 'Use the server’s own setting for root again?', 'ServerDock takes its line away. The server’s own setting then counts, which may allow more.', 'Use the server’s setting')}>Use the server’s own setting<span class="sr"> for root</span></button>
					{/if}
				</div>
				{#if p.root !== 'keys' && p.root !== 'off' && p.refusals.root_keys}<p class="hint" id="root-keys-why">Root with a key only: {p.refusals.root_keys}</p>{/if}
				{#if p.root !== 'off' && p.refusals.root_off}<p class="hint" id="root-off-why">Turn root sign-in off: {p.refusals.root_off}</p>{/if}
			</Card>
		</div>

		<Card id="keys" title="Keys on this server" landmark={false}>
			{#if withKeys.length}
				<ul class="plain" role="list">
					{#each withKeys as a (a.name)}<li><b>{a.name}</b> <span class="small">{a.root || a.sudo ? 'can act as root' : 'cannot act as root, so it does not count'}</span> <span>{a.keys.map((k) => k.name || `${k.fingerprint.slice(0, 18)}…`).join(', ')}</span></li>{/each}
				</ul>
			{:else if !unread}<p>No account has a key.</p>{/if}
			{#if unread}<p><StatusIcon name="warn" /> The keys of some accounts could not be read.</p>{/if}
			<p><a href="/servers/local/settings">Add or remove keys</a></p>
		</Card>
	{:else if !keysError}<p class="note">Reading…</p>{/if}

	<div class="duo">
		<Card id="failed" title="Failed sign-ins, last 24 hours" landmark={false}>
			{#if signInsFailed || (signIns && !signIns.known)}
				<p><Badge symbol="?" word="Unknown" tone="dashed" /> The server’s log could not be read. This does not mean there were none.</p>
			{:else if signIns}
				<p><b>{signIns.more ? 'More than ' : ''}{signIns.failed}</b> connections did not get in. This is normal for a server on the internet.</p>
				{#if !signIns.judged}<p><StatusIcon name="warn" /> There were too many lines to say whether a password was guessed.</p>{/if}
				{#if signIns.since * 1000 > Date.now() - 23 * 3600_000}<p class="note">The log only goes back to {when(signIns.since * 1000)}.</p>{/if}
				{#if signIns.top.length}
					<ul class="plain" role="list" aria-label="Addresses with the most failures">
						{#each signIns.top as a (a.address)}<li><code>{a.address}</code> <span>{a.count}</span></li>{/each}
					</ul>
				{/if}
				{#each signIns.guessed as g (g.address + g.account)}<p><StatusIcon name="warn" /> {g.address} signed in as {g.account} with a password after many failed tries. If that was not you, change the password and look at the server.</p>{/each}
			{:else}<p class="note">Reading…</p>{/if}
		</Card>

		<Card id="out" title="If you are locked out" landmark={false}>
			<CopyCommand say="From your provider’s console, this takes ServerDock’s SSH settings away:" text={RESET} />
			<CopyCommand say="Without ServerDock (not while a change waits):" text={BY_HAND} />
		</Card>
	</div>
</JobsGate>

<style>
	.keep {
		margin: 0 0 1.125rem;
		padding: 0.75rem 1rem;
		border: 2px solid var(--amber);
		border-radius: 0.75rem;
		background: var(--surface);
	}
	.keep p {
		margin: 0 0 0.5rem;
	}
	.clock {
		font-weight: 700;
		font-variant-numeric: tabular-nums;
	}
	.btns,
	.keep .actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.said:not(:empty) {
		font-weight: 600;
	}
	.said:empty {
		margin: 0;
	}
	.state {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.625rem;
		margin: 0 0 0.875rem;
	}
	.plain {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.plain li {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		gap: 1rem;
		padding: 0.5rem 0;
		border-bottom: 1px solid var(--line);
		overflow-wrap: anywhere;
	}
	.plain li:last-child {
		border-bottom: 0;
	}
</style>
