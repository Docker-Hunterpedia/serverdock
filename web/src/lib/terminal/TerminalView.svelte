<script lang="ts">
	// One terminal on a page (plan 0047): an app's container, or the shell on the server. xterm.js is loaded when a
	// terminal is asked for, not before. The Tab key belongs to the shell, so Shift+F6 leaves it (WCAG 2.1.2), both ways.
	// A lost connection is said; the page never opens another terminal by itself.
	import { onDestroy, tick, untrack, type Snippet } from 'svelte';
	import { beforeNavigate, goto } from '$app/navigation';
	import ConfirmDialog from '../ConfirmDialog.svelte';
	import StatusIcon from '../StatusIcon.svelte';
	import { ApiError, Cancelled, runAction, signedOutReason } from '../api';
	import * as proto from '../terminalproto';
	import type { Terminal } from './xterm';

	const SR_KEY = 'sd.terminal.screenreader';
	const ESC = '\x1b';

	type Props = {
		/** What this page's terminal is of: when it changes, the one that is open ends. */
		ident: string;
		/** Asks the server for a terminal; target names it for the person ("shop/web"). */
		start: () => Promise<{ target: () => string; open: () => Promise<{ id: string; attach_key: string; max_seconds: number }> }>;
		/** What is shown before one is open. Its button, or the field that was refused, is marked data-refocus, for after a refusal. */
		closed: Snippet<[open: () => void, opening: boolean]>;
		/** Each terminal needs what that form asks: "Open a new one" goes back to it. */
		askAgain?: boolean;
		/** A lost connection may leave a process running: not so for the shell on the server, whose every process ends with it. */
		lostMayRun?: boolean;
		/** Shown for as long as a terminal is open. */
		keep?: string;
		/** Added to why a terminal ended, when it was open. */
		after?: string;
		/** A terminal was opened or is over. */
		onchange?: () => void;
	};
	let { ident, start, closed, askAgain = false, lostMayRun = true, keep = '', after = '', onchange }: Props = $props();

	let root: HTMLDivElement | undefined = $state();
	let phase = $state<'closed' | 'opening' | 'open' | 'ended'>('closed');
	let target = $state('');
	let error = $state('');
	let announcement = $state('');
	let alarm = $state('');
	let warning = $state('');
	let warningKind = '';
	let ending = $state(false);
	let left = $state('');
	let ended = $state<{ text: string; unsure: boolean; never: boolean }>();
	let screenReader = $state(remembered());

	let box: HTMLDivElement | undefined = $state();
	let toolbar: HTMLDivElement | undefined = $state();
	let endHeading: HTMLHeadingElement | undefined = $state();
	let confirmDialog: ConfirmDialog | undefined = $state();

	let term: Terminal | undefined;
	let socket: WebSocket | undefined;
	let observer: ResizeObserver | undefined;
	let clock: ReturnType<typeof setInterval> | undefined;
	let resize: ReturnType<typeof setTimeout> | undefined;
	let gone = false;
	let asking = false;
	let leaving = false;
	// Focus came by the keyboard (Tab or Shift+F6): only then is the way out said again.
	let arrived = false;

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
	function type(text: string) {
		// Typing restarts the idle time, so that warning is over, and a refused paste's is past. The time limit's stays.
		if (warningKind === 'idle' || warningKind === 'paste') warning = warningKind = '';
		proto.dataFrames(text).forEach(send);
	}
	const say = (text: string) => {
		announcement = '';
		void tick().then(() => (announcement = text));
	};
	// A time warning interrupts: busy output read by a screen reader must not hide it.
	const sayNow = (text: string) => {
		alarm = '';
		void tick().then(() => (alarm = text));
	};

	// Set while xterm.js sends what this page itself gave it to paste.
	let pasting = false;

	/**
	 * Everything that reaches the shell passes xterm.js's data event. A single key press goes as it is; anything else
	 * is text from somewhere (a paste, a phone keyboard's clipboard bar, dictation) and is taken as such.
	 */
	function fromTerminal(data: string) {
		if (proto.isFocusReport(data)) return;
		if (pasting || proto.isKeyPress(data)) type(data);
		else void take(data, type);
	}

	function paste(text: string) {
		pasting = true;
		term?.paste(text);
		pasting = false;
	}

	/** The one way in for text: cleaned, and asked about first when it has a line break. */
	async function take(raw: string, deliver: (text: string) => void) {
		const text = proto.cleanText(raw);
		if (new TextEncoder().encode(text).length > proto.MAX_PASTE) {
			// Said, but never written over what says that the terminal is about to end.
			if (warningKind !== 'idle' && warningKind !== 'limit') {
				warningKind = 'paste';
				warning = proto.TOO_MUCH;
			}
			say(proto.TOO_MUCH);
			return;
		}
		if (!/[\r\n]/.test(text)) {
			if (text) deliver(text);
			return;
		}
		if (asking) return;
		asking = true;
		const all = text.replace(/(\r\n|\r|\n)$/, '').split(/\r\n|\r|\n/);
		const shown = all.slice(0, 3).map((l) => (l.length > 80 ? `${l.slice(0, 80)}…` : l));
		const ok = await confirmDialog?.ask({
			title: all.length < 2 ? `Paste a line that runs at once into ${target}?` : `Paste ${all.length} lines into ${target}?`,
			lines: ['The shell may run each line as it arrives. It begins:', ...shown.filter((l) => l.trim()), ...(all.length > 3 ? ['…'] : [])],
			confirm: 'Paste'
		});
		asking = false;
		if (ok && phase === 'open') deliver(text);
		term?.focus();
	}

	// Paste, drop and input with a line break are taken before xterm.js sees them.
	function guardText(node: HTMLElement) {
		const taken = (e: Event, text: string) => {
			e.preventDefault();
			e.stopImmediatePropagation();
			void take(text, paste);
		};
		const onPaste = (e: ClipboardEvent) => taken(e, e.clipboardData?.getData('text/plain') ?? '');
		const onDrop = (e: DragEvent) => taken(e, e.dataTransfer?.getData('text/plain') ?? '');
		const onInput = (e: InputEvent) => {
			const text = e.data ?? e.dataTransfer?.getData('text/plain') ?? '';
			if (e.inputType !== 'insertCompositionText' && /[\r\n]/.test(text)) taken(e, text);
		};
		node.addEventListener('paste', onPaste, true);
		node.addEventListener('drop', onDrop, true);
		node.addEventListener('beforeinput', onInput, true);
		return () => {
			node.removeEventListener('paste', onPaste, true);
			node.removeEventListener('drop', onDrop, true);
			node.removeEventListener('beforeinput', onInput, true);
		};
	}

	const refocus = () => root?.querySelector<HTMLElement>('button[data-refocus], input[data-refocus], [data-refocus] input')?.focus();

	async function again() {
		if (!askAgain) return open();
		phase = 'closed';
		ended = undefined;
		await tick();
		refocus();
	}

	async function open() {
		if (phase === 'opening' || phase === 'open') return;
		release();
		phase = 'opening';
		error = '';
		warning = warningKind = alarm = '';
		ending = false;
		ended = undefined;
		const was = ident;
		try {
			const wanted = await start();
			target = wanted.target();
			// xterm.js first: a terminal that cannot be shown is not opened.
			const xterm = await import('./xterm');
			const out = await wanted.open();
			// Left while it was being opened: nobody will attach, so it does not wait on the server.
			if (gone || ident !== was) return void runAction('terminal.end', { id: out.id }).catch(() => {});
			phase = 'open';
			await tick();
			attach(xterm, out.id, out.attach_key, out.max_seconds);
		} catch (e) {
			if (gone) return;
			phase = 'closed';
			if (e instanceof ApiError && e.status === 401) return void goto(`/signed-out?reason=${signedOutReason(e.code)}`);
			if (!(e instanceof Cancelled)) error = e instanceof ApiError ? e.message : 'The terminal could not be loaded. Reload the page and try again.';
			await tick();
			refocus();
		}
		onchange?.();
	}

	function attach(xterm: typeof import('./xterm'), id: string, key: string, maxSeconds: number) {
		const theme = () => {
			const style = getComputedStyle(document.documentElement);
			const colour = (name: string) => style.getPropertyValue(name).trim();
			return { background: colour('--surface'), foreground: colour('--text'), cursor: colour('--text'), selectionBackground: colour('--line') };
		};
		const t = new xterm.Terminal({
			cursorBlink: !matchMedia('(prefers-reduced-motion: reduce)').matches,
			minimumContrastRatio: matchMedia('(prefers-contrast: more)').matches ? 7 : 4.5,
			screenReaderMode: screenReader,
			fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
			scrollback: 1000,
			// The size follows the page's text size.
			fontSize: Math.round(parseFloat(getComputedStyle(document.documentElement).fontSize) * 0.9375),
			theme: theme(),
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
		t.textarea?.setAttribute('aria-label', `Terminal input, ${target}`);
		t.textarea?.addEventListener('focus', () => {
			if (arrived) say('In the terminal. Shift+F6 leaves it.');
			arrived = false;
		});
		// The theme can change while the terminal is open, by the switch or by the system.
		const recolour = () => (t.options.theme = theme());
		const switched = new MutationObserver(recolour);
		switched.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
		const system = matchMedia('(prefers-color-scheme: dark)');
		system.addEventListener('change', recolour);
		unwatch = () => {
			switched.disconnect();
			system.removeEventListener('change', recolour);
		};
		t.attachCustomKeyEventHandler((e) => !(e.key === 'F6' && e.shiftKey));
		t.onData(fromTerminal);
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
		let connected = false;
		// The server is heard from every 30 s: a connection that went silent is lost, though the browser may not know yet.
		let heard = Date.now();
		s.onopen = () => {
			connected = true;
			heard = Date.now();
			send(proto.frame(proto.ATTACH, encoder.encode(key)));
			send(proto.sizeFrame(t.cols, t.rows));
			if (ending) return send(proto.frame(proto.END));
			// Focus first, then the one message with the target and the way out.
			arrived = false;
			t.focus();
			say(`Terminal open in ${target}. Shift+F6 moves between the terminal and its buttons.`);
		};
		s.onmessage = (m) => {
			if (s !== socket) return;
			heard = Date.now();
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
				const n = JSON.parse(decoder.decode(payload)) as proto.Notice;
				if (n.warning === 'alive') return;
				warningKind = n.warning;
				warning = proto.noticeText(n);
				if (n.warning === 'input_dropped') say(warning);
				else sayNow(warning);
			} else if (msg[0] === proto.END) {
				end = JSON.parse(decoder.decode(payload)) as proto.End;
				void finished(end);
			}
		};
		s.onclose = () => {
			// Without an end message nobody has confirmed that the shell is gone. A socket that never opened had none.
			if (s === socket && !end) void finished(connected ? { reason: 'connection_lost', may_still_run: lostMayRun } : { reason: 'not_opened', may_still_run: false });
		};

		const until = Date.now() + maxSeconds * 1000;
		const show = () => {
			const minutes = Math.max(0, Math.ceil((until - Date.now()) / 60_000));
			left = `Ends in at most ${minutes} ${minutes === 1 ? 'minute' : 'minutes'}.`;
			if (connected && !end && Date.now() - heard > proto.SILENT_MS) void finished((end = { reason: 'connection_lost', may_still_run: lostMayRun }));
		};
		show();
		clock = setInterval(show, 10_000);
	}

	async function finished(e: proto.End) {
		const never = e.reason === 'not_opened';
		// A container that was stopped says enough about what runs in it.
		const more = after && !never && e.reason !== 'container_stopped' ? ` ${after}` : '';
		ended = { text: proto.endText(e) + more, unsure: e.may_still_run, never };
		phase = 'ended';
		// A question about a terminal that is over has no answer left.
		confirmDialog?.close();
		release();
		onchange?.();
		say(never ? ended.text : `The terminal ended. ${ended.text}${e.may_still_run ? ` ${proto.MAY_STILL_RUN}` : ''}`);
		await tick();
		endHeading?.focus();
	}

	let unwatch = () => {};

	function release() {
		unwatch();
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

	// A page is reused for another app or server: the terminal of the one before ends.
	let shown = '';
	$effect(() => {
		const now = ident;
		untrack(() => {
			if (shown && shown !== now) {
				send(proto.frame(proto.END));
				release();
				phase = 'closed';
				error = warning = '';
				ended = undefined;
			}
			shown = now;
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

	function endNow() {
		ending = true;
		send(proto.frame(proto.END));
	}

	/** For a dialog around the terminal: closing it ends the shell, so ask first. False: it stays open. */
	export async function mayClose() {
		if (phase !== 'open') return true;
		const ok = await confirmDialog?.ask({ title: `Close and end the terminal in ${target}?`, lines: ['The terminal ends when you close it.', ...(keep ? [keep] : [])], confirm: 'Close', danger: true });
		if (ok && phase === 'open') endNow();
		return !!ok;
	}

	async function endTerminal() {
		if (ending) return;
		const ok = await confirmDialog?.ask({
			title: `End the terminal in ${target}?`,
			lines: ['The shell stops, and so do the programs you started from it, also those in the background.', ...(keep ? [keep] : [])],
			confirm: 'End terminal',
			danger: true
		});
		if (ok && phase === 'open') endNow();
	}

	// Another page of the panel ends the terminal: ask first. Leaving the panel is asked by the browser.
	beforeNavigate((nav) => {
		if (phase !== 'open' || leaving || nav.to?.url.pathname.startsWith('/signed-out')) return;
		const to = nav.to?.url;
		nav.cancel();
		if (nav.willUnload || !to) return;
		void confirmDialog
			?.ask({ title: `Leave and end the terminal in ${target}?`, lines: ['The terminal ends when you leave this page.', ...(keep ? [keep] : [])], confirm: 'Leave', danger: true })
			.then(async (ok) => {
				if (!ok) return;
				leaving = true;
				await goto(to);
				leaving = false;
			});
	});

	function key(sequence: string) {
		type(sequence);
		term?.focus();
	}
	// Programs like editors ask for another form of the arrow keys.
	const arrow = (letter: string) => key(`${ESC}${term?.modes.applicationCursorKeysMode ? 'O' : '['}${letter}`);

	function leaveOrEnter(e: KeyboardEvent) {
		if (phase !== 'open') return;
		const inside = box?.contains(document.activeElement);
		if (e.key === 'Tab' && !inside) arrived = true;
		if (e.key !== 'F6' || !e.shiftKey) return;
		e.preventDefault();
		if (inside) toolbar?.querySelector('button')?.focus();
		else {
			arrived = true;
			term?.focus();
		}
	}
</script>

<svelte:window onkeydown={leaveOrEnter} onkeyup={(e) => e.key === 'Tab' && (arrived = false)} />
<ConfirmDialog bind:this={confirmDialog} />
<p class="sr" role="status">{announcement}</p>
<p class="sr" role="alert">{alarm}</p>

<div bind:this={root}>
	{#if error}<p class="txt" role="alert"><StatusIcon name="error" /> {error}</p>{/if}
	{#if phase === 'closed' || phase === 'opening'}
		{@render closed(open, phase === 'opening')}
	{:else if phase === 'open'}
		<p class="txt" id="terminal-keys">Tab goes to the shell. Press Shift+F6 to move between the terminal and these buttons.</p>
		<div class="acts keys" role="group" aria-label="Terminal keys" bind:this={toolbar}>
			<button type="button" class="reader" aria-pressed={screenReader} onclick={toggleScreenReader}>{#if screenReader}<span aria-hidden="true">✓</span>{' '}{/if}Easier for screen readers</button>
			<button type="button" onclick={() => key(ESC)}>Esc</button>
			<button type="button" onclick={() => key('\t')}>Tab</button>
			<button type="button" onclick={() => key('\x03')}>Ctrl-C</button>
			<button type="button" onclick={() => arrow('D')} aria-label="Left arrow">←</button>
			<button type="button" onclick={() => arrow('A')} aria-label="Up arrow">↑</button>
			<button type="button" onclick={() => arrow('B')} aria-label="Down arrow">↓</button>
			<button type="button" onclick={() => arrow('C')} aria-label="Right arrow">→</button>
			<button type="button" class="end" onclick={endTerminal} aria-disabled={ending ? 'true' : undefined}>{ending ? 'Ending…' : 'End terminal'}</button>
		</div>
		<p class="note">{left}</p>
		{#if keep}<p class="txt" data-testid="terminal-keep">{keep}</p>{/if}
		{#if warning}<p class="txt" data-testid="terminal-warning"><StatusIcon name="warn" /> {warning}</p>{/if}
		<a class="skip" href="#after-terminal">Skip the terminal</a>
		<figure class="frame">
			<figcaption>{target}</figcaption>
			<div class="screen" data-testid="terminal-screen" bind:this={box} {@attach guardText}></div>
		</figure>
		<span id="after-terminal" tabindex="-1"></span>
	{:else if ended}
		<h3 tabindex="-1" bind:this={endHeading}>{ended.never ? 'The terminal did not open' : 'The terminal ended'}</h3>
		<p class="txt" data-testid="terminal-end">{ended.text}</p>
		{#if ended.unsure}<p class="txt" data-testid="terminal-unsure"><StatusIcon name="warn" /> {proto.MAY_STILL_RUN}</p>{/if}
		<div class="acts"><button type="button" class="primary" onclick={again}>{ended.never ? 'Try again' : 'Open a new one'}</button></div>
	{/if}
</div>

<style>
	.txt {
		margin: 0 0 0.75rem;
		max-width: 44rem;
	}
	.keys {
		flex-wrap: wrap;
	}
	.reader[aria-pressed='true'] {
		border: 2px solid var(--text);
		font-weight: 700;
	}
	.end {
		margin-inline-start: auto;
	}
	.frame:focus-within {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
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
