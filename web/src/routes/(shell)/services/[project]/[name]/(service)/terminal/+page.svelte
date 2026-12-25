<script lang="ts">
	// The terminal in the app's container (plan 0047). xterm.js is loaded when "Open terminal" is pressed, not before.
	// The Tab key belongs to the shell, so Shift+F6 leaves it (WCAG 2.1.2), both ways. A lost connection is said; the
	// page never opens another terminal by itself.
	import { onDestroy, tick, untrack } from 'svelte';
	import Card from '../../../../../../../lib/Card.svelte';
	import ConfirmDialog from '../../../../../../../lib/ConfirmDialog.svelte';
	import StatusIcon from '../../../../../../../lib/StatusIcon.svelte';
	import { ApiError, Cancelled, runAction, withStepUp } from '../../../../../../../lib/api';
	import { useService } from '../../../../../../../lib/servicectx.svelte';
	import * as proto from '../../../../../../../lib/terminalproto';
	import type { Terminal } from '../../../../../../../lib/terminal/xterm';

	const SR_KEY = 'sd.terminal.screenreader';
	const ESC = '\x1b';

	const ctx = useService();
	const containers = $derived(ctx.service?.instances ?? []);
	let instance = $state('');
	let phase = $state<'closed' | 'opening' | 'open' | 'ended'>('closed');
	let target = $state('');
	let error = $state('');
	let announcement = $state('');
	let warning = $state('');
	let left = $state('');
	let ended = $state<{ text: string; unsure: boolean }>();
	let screenReader = $state(remembered());

	let box: HTMLDivElement | undefined = $state();
	let toolbar: HTMLDivElement | undefined = $state();
	let endHeading: HTMLHeadingElement | undefined = $state();
	let confirmPaste: ConfirmDialog | undefined = $state();

	let term: Terminal | undefined;
	let socket: WebSocket | undefined;
	let observer: ResizeObserver | undefined;
	let clock: ReturnType<typeof setInterval> | undefined;
	let resize: ReturnType<typeof setTimeout> | undefined;
	let gone = false;

	function remembered() {
		try {
			return localStorage.getItem(SR_KEY) === '1';
		} catch {
			return false;
		}
	}

	const send = (msg: Uint8Array<ArrayBuffer>) => {
		if (socket?.readyState === WebSocket.OPEN) socket.send(msg);
	};
	const type = (text: string) => proto.dataFrames(text).forEach(send);
	const say = (text: string) => {
		announcement = '';
		void tick().then(() => (announcement = text));
	};

	async function open() {
		if (phase === 'opening' || phase === 'open') return;
		release();
		phase = 'opening';
		error = '';
		warning = '';
		ended = undefined;
		const ref = ctx.ref;
		const which = containers.length > 1 ? instance || containers[0].name : '';
		target = which ? `${ref}, container ${which}` : ref;
		try {
			// xterm.js first: a terminal that cannot be shown is not opened.
			const xterm = await import('../../../../../../../lib/terminal/xterm');
			const out = await withStepUp(() => runAction<{ id: string; max_seconds: number }>('terminal.open', { service: ref, ...(which ? { instance: which } : {}) }), `to open a terminal in ${target}`, 'Open terminal');
			if (gone || ctx.ref !== ref) return;
			phase = 'open';
			await tick();
			attach(xterm, out.id, out.max_seconds);
		} catch (e) {
			if (gone) return;
			phase = 'closed';
			if (e instanceof Cancelled) return;
			error = e instanceof ApiError ? e.message : 'The terminal could not be loaded. Reload the page and try again.';
		}
	}

	function attach(xterm: typeof import('../../../../../../../lib/terminal/xterm'), id: string, maxSeconds: number) {
		const style = getComputedStyle(document.documentElement);
		const colour = (name: string) => style.getPropertyValue(name).trim();
		const t = new xterm.Terminal({
			cursorBlink: !matchMedia('(prefers-reduced-motion: reduce)').matches,
			minimumContrastRatio: matchMedia('(prefers-contrast: more)').matches ? 7 : 4.5,
			screenReaderMode: screenReader,
			fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
			scrollback: 1000,
			theme: { background: colour('--surface'), foreground: colour('--text'), cursor: colour('--text'), selectionBackground: colour('--line') },
			// Links that a program prints are text.
			linkHandler: { activate: () => {} }
		});
		term = t;
		const fit = new xterm.FitAddon();
		t.loadAddon(fit);
		const encoder = new TextEncoder();
		proto.guardQueries(t, (text) => send(proto.frame(proto.ANSWER, encoder.encode(text))));
		t.open(box!);
		fit.fit();
		t.textarea?.setAttribute('aria-describedby', 'terminal-keys');
		t.textarea?.addEventListener('focus', () => say('In the terminal. Shift+F6 leaves it.'));
		t.attachCustomKeyEventHandler((e) => !(e.key === 'F6' && e.shiftKey));
		t.onData((data) => {
			if (!proto.isFocusReport(data)) type(data);
		});
		t.onResize(({ cols, rows }) => {
			clearTimeout(resize);
			resize = setTimeout(() => send(proto.sizeFrame(cols, rows)), 200);
		});
		observer = new ResizeObserver(() => fit.fit());
		observer.observe(box!);
		// On a small screen it opens below the fold, where nothing is drawn.
		box!.scrollIntoView({ block: 'nearest' });

		const s = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/v1/terminals/${encodeURIComponent(id)}/attach`);
		socket = s;
		s.binaryType = 'arraybuffer';
		let end: proto.End | undefined;
		let taken = 0;
		const decoder = new TextDecoder();
		s.onopen = () => {
			send(proto.sizeFrame(t.cols, t.rows));
			say(`Terminal open in ${target}. Shift+F6 moves between the terminal and its buttons.`);
			t.focus();
		};
		s.onmessage = (m) => {
			if (s !== socket) return;
			const msg = new Uint8Array(m.data as ArrayBuffer);
			const payload = msg.subarray(1);
			if (msg[0] === proto.DATA) {
				const n = payload.length;
				t.write(payload, () => {
					taken += n;
					if (taken >= 32 * 1024) {
						send(proto.ackFrame(taken));
						taken = 0;
					}
				});
			} else if (msg[0] === proto.NOTICE) {
				warning = proto.noticeText(JSON.parse(decoder.decode(payload)) as proto.Notice);
				say(warning);
			} else if (msg[0] === proto.END) {
				end = JSON.parse(decoder.decode(payload)) as proto.End;
				void finished(end);
			}
		};
		s.onclose = () => {
			// Without an end message nobody has confirmed that the shell is gone.
			if (s === socket && !end) void finished({ reason: 'connection_lost', may_still_run: true });
		};

		const until = Date.now() + maxSeconds * 1000;
		const show = () => {
			const minutes = Math.max(0, Math.ceil((until - Date.now()) / 60_000));
			left = `Ends in at most ${minutes} ${minutes === 1 ? 'minute' : 'minutes'}.`;
		};
		show();
		clock = setInterval(show, 10_000);
	}

	async function finished(e: proto.End) {
		ended = { text: proto.endText(e), unsure: e.may_still_run };
		phase = 'ended';
		release();
		say(`The terminal ended. ${ended.text}${e.may_still_run ? ` ${proto.MAY_STILL_RUN}` : ''}`);
		await tick();
		endHeading?.focus();
	}

	function release() {
		clearInterval(clock);
		clearTimeout(resize);
		observer?.disconnect();
		const s = socket;
		socket = undefined;
		s?.close();
		term?.dispose();
		term = undefined;
		left = '';
	}

	// The page is reused when another app's terminal page is opened: the terminal of the one before ends.
	let shown = '';
	$effect(() => {
		const ref = ctx.ref;
		untrack(() => {
			if (shown && shown !== ref) {
				send(proto.frame(proto.END));
				release();
				phase = 'closed';
				instance = error = warning = '';
				ended = undefined;
			}
			shown = ref;
		});
	});

	onDestroy(() => {
		gone = true;
		send(proto.frame(proto.END));
		release();
	});

	function toggleScreenReader() {
		screenReader = !screenReader;
		if (term) term.options.screenReaderMode = screenReader;
		try {
			localStorage.setItem(SR_KEY, screenReader ? '1' : '0');
		} catch {
			// Not remembered on this device.
		}
	}

	function key(sequence: string) {
		type(sequence);
		term?.focus();
	}
	// Programs like editors ask for another form of the arrow keys.
	const arrow = (letter: string) => key(`${ESC}${term?.modes.applicationCursorKeysMode ? 'O' : '['}${letter}`);

	function leaveOrEnter(e: KeyboardEvent) {
		if (e.key !== 'F6' || !e.shiftKey || phase !== 'open') return;
		e.preventDefault();
		if (box?.contains(document.activeElement)) toolbar?.querySelector('button')?.focus();
		else term?.focus();
	}

	// A paste of several lines runs them: ask first. This listener runs before xterm's own.
	function guardPaste(node: HTMLElement) {
		const paste = async (e: ClipboardEvent) => {
			const text = e.clipboardData?.getData('text/plain') ?? '';
			const lines = text.replace(/(\r?\n|\r)$/, '').split(/\r?\n|\r/).length;
			if (lines < 2 && !/[\r\n]$/.test(text)) return;
			e.preventDefault();
			e.stopImmediatePropagation();
			const ok = await confirmPaste?.ask({
				title: lines < 2 ? 'Paste a line that runs at once?' : `Paste ${lines} lines?`,
				lines: ['The shell may run each line as it arrives.'],
				confirm: 'Paste'
			});
			if (ok) term?.paste(text);
			term?.focus();
		};
		node.addEventListener('paste', paste, true);
		return { destroy: () => node.removeEventListener('paste', paste, true) };
	}
</script>

<svelte:window onkeydown={leaveOrEnter} />
<ConfirmDialog bind:this={confirmPaste} />
<p class="sr" role="status">{announcement}</p>

<Card id="terminal" title="Terminal" subpage testid="terminal">
	{#if ctx.service?.server && ctx.service.server !== 'local'}
		<p class="note">Terminals work on this server only. This app runs on {ctx.service.server}.</p>
	{:else if ctx.deploys && !ctx.live}
		<p class="note">There is no running container: deploy the app first.</p>
	{:else}
		{#if error}<p class="txt" role="alert"><StatusIcon name="error" /> {error}</p>{/if}
		{#if phase === 'closed' || phase === 'opening'}
			<p class="txt">A shell inside the app's container, with the app's own user. ServerDock records that you opened this terminal, not what you type. The shell uses the app's own memory limit. Programs you start in the background end with it.</p>
			{#if containers.length > 1}
				<p class="pick">
					<label for="terminal-instance">Container</label>
					<select id="terminal-instance" bind:value={instance}>
						<option value="">{containers[0].name}</option>
						{#each containers.slice(1) as c (c.name)}<option value={c.name}>{c.name}</option>{/each}
					</select>
				</p>
			{/if}
			<div class="acts"><button type="button" class="primary" onclick={open} aria-disabled={phase === 'opening' ? 'true' : undefined}>{phase === 'opening' ? 'Opening…' : 'Open terminal'}</button></div>
		{:else if phase === 'open'}
			<p class="txt" id="terminal-keys">Tab goes to the shell. Press Shift+F6 to move between the terminal and these buttons.</p>
			<div class="acts keys" role="group" aria-label="Terminal keys" bind:this={toolbar}>
				<button type="button" aria-pressed={screenReader} onclick={toggleScreenReader}>Easier for screen readers</button>
				<button type="button" onclick={() => key(ESC)}>Esc</button>
				<button type="button" onclick={() => key('\t')}>Tab</button>
				<button type="button" onclick={() => key('\x03')}>Ctrl-C</button>
				<button type="button" onclick={() => arrow('D')} aria-label="Left arrow">←</button>
				<button type="button" onclick={() => arrow('A')} aria-label="Up arrow">↑</button>
				<button type="button" onclick={() => arrow('B')} aria-label="Down arrow">↓</button>
				<button type="button" onclick={() => arrow('C')} aria-label="Right arrow">→</button>
				<button type="button" onclick={() => send(proto.frame(proto.END))}>End</button>
			</div>
			<p class="note">{left}</p>
			{#if warning}<p class="txt" data-testid="terminal-warning"><StatusIcon name="warn" /> {warning}</p>{/if}
			<a class="skip" href="#after-terminal">Skip the terminal</a>
			<figure class="frame">
				<figcaption>{target}</figcaption>
				<div class="screen" data-testid="terminal-screen" bind:this={box} use:guardPaste></div>
			</figure>
			<span id="after-terminal" tabindex="-1"></span>
		{:else if ended}
			<h3 tabindex="-1" bind:this={endHeading}>The terminal ended</h3>
			<p class="txt" data-testid="terminal-end">{ended.text}</p>
			{#if ended.unsure}<p class="txt" data-testid="terminal-unsure"><StatusIcon name="warn" /> {proto.MAY_STILL_RUN}</p>{/if}
			<div class="acts"><button type="button" class="primary" onclick={open}>Open a new one</button></div>
		{/if}
	{/if}
</Card>

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
	.keys {
		flex-wrap: wrap;
	}
	.skip {
		display: inline-block;
		margin-bottom: 0.5rem;
	}
	.frame {
		margin: 0;
		border: 1px solid var(--line);
		border-radius: 0.5rem;
		overflow: hidden;
	}
	figcaption {
		padding: 0.25rem 0.5rem;
		border-bottom: 1px solid var(--line);
		background: var(--surface-soft);
		overflow-wrap: anywhere;
	}
	.screen {
		height: min(24rem, 60vh);
		min-width: 0;
		padding: 0.25rem;
	}
</style>
