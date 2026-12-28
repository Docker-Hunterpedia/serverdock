<script lang="ts">
	// The board of a project: cards that can be dragged, a ground that pans and zooms, lines from each service to those it
	// uses. Card positions are kept in this browser. Everything moves by transforms; nothing is measured while dragging.
	import { onMount, tick } from 'svelte';
	import { createEntries, serviceMenu } from './actions';
	import CardFace from './CardFace.svelte';
	import { openMenu } from './pop.svelte';
	import PIcon from './PIcon.svelte';
	import { services, shop, say } from './state.svelte';

	const W = 248;
	const H = 156;
	const KEY = 'sd-preview-canvas';
	type P = { x: number; y: number };

	// The tidy layout: each service one column right of those that use it, and the two example networks side by side.
	const TIDY: Record<string, P> = {
		web: { x: 0, y: 0 },
		api: { x: 376, y: 0 },
		db: { x: 752, y: 0 },
		worker: { x: 376, y: 236 },
		cache: { x: 752, y: 236 },
		mailer: { x: 0, y: 236 }
	};
	/** A new service goes under what is there. */
	const spare = (i: number): P => ({ x: (i % 4) * 376, y: 472 + Math.floor(i / 4) * 236 });
	const tidy = () => {
		let n = 0;
		return Object.fromEntries(services().map((s) => [s.name, TIDY[s.name] ? { ...TIDY[s.name] } : spare(n++)]));
	};

	function saved(): Record<string, Record<string, P>> {
		try {
			return JSON.parse(localStorage.getItem(KEY) ?? '{}');
		} catch {
			return {};
		}
	}
	let pos: Record<string, P> = $state({ ...tidy(), ...saved()[shop.env] });
	function keep() {
		try {
			localStorage.setItem(KEY, JSON.stringify({ ...saved(), [shop.env]: pos }));
		} catch {
			/* blocked storage: kept only while the page is open */
		}
	}
	$effect.pre(() => {
		for (const s of services()) if (!pos[s.name]) pos[s.name] = TIDY[s.name] ?? spare(Math.max(0, Object.keys(pos).length - Object.keys(TIDY).length));
	});
	const at = (name: string): P => pos[name] ?? { x: 0, y: 0 };

	// ---- the lines ---------------------------------------------------------
	let hot = $state('');
	const links = $derived(services().flatMap((s) => s.uses.filter((u) => services().some((o) => o.name === u)).map((u) => ({ from: s.name, to: u }))));
	function line(from: string, to: string) {
		const a = at(from);
		const b = at(to);
		const dx = b.x - a.x;
		if (Math.abs(dx) > W + 24) {
			const right = dx > 0;
			const x1 = a.x + (right ? W : 0);
			const x2 = b.x + (right ? -5 : W + 5);
			const [y1, y2] = [a.y + H / 2, b.y + H / 2];
			const bend = (x2 - x1) / 2;
			return { d: `M${x1} ${y1}C${x1 + bend} ${y1} ${x2 - bend} ${y2} ${x2} ${y2}`, x: x2, y: y2 };
		}
		const down = b.y > a.y;
		const [x1, x2] = [a.x + W / 2, b.x + W / 2];
		const y1 = a.y + (down ? H : 0);
		const y2 = b.y + (down ? -5 : H + 5);
		const bend = (y2 - y1) / 2;
		return { d: `M${x1} ${y1}C${x1} ${y1 + bend} ${x2} ${y2 - bend} ${x2} ${y2}`, x: x2, y: y2 };
	}

	// ---- network frames ----------------------------------------------------
	const frames = $derived(
		!shop.showNetworks
			? []
			: shop.networks.flatMap((n, i) => {
					const m = n.members.filter((name) => services().some((s) => s.name === name)).map(at);
					if (!m.length) return [];
					const pad = 20 + (i % 3) * 10;
					const x = Math.min(...m.map((p) => p.x)) - pad;
					const y = Math.min(...m.map((p) => p.y)) - pad - 22;
					return [{ name: n.name, noInternet: n.noInternet, i, x, y, w: Math.max(...m.map((p) => p.x)) + W + pad - x, h: Math.max(...m.map((p) => p.y)) + H + pad - y }];
				})
	);

	// ---- the view ----------------------------------------------------------
	let el: HTMLElement | undefined = $state();
	let view = $state({ x: 0, y: 0, k: 1 });
	let animate = $state(false);
	let panning = $state(false);
	let dragging = $state('');
	const clampK = (k: number) => Math.min(2, Math.max(0.3, k));
	function zoomAt(k: number, px: number, py: number) {
		const next = clampK(k);
		const f = next / view.k;
		view = { x: px - (px - view.x) * f, y: py - (py - view.y) * f, k: next };
	}
	const zoomBy = (f: number) => el && zoomAt(view.k * f, el.clientWidth / 2, el.clientHeight / 2);
	function fit() {
		if (!el || !services().length) return;
		const p = services().map((s) => at(s.name));
		const boxes = [...p.map((q) => ({ x: q.x, y: q.y, w: W, h: H })), ...frames];
		const x = Math.min(...boxes.map((b) => b.x));
		const y = Math.min(...boxes.map((b) => b.y));
		const w = Math.max(...boxes.map((b) => b.x + b.w)) - x;
		const h = Math.max(...boxes.map((b) => b.y + b.h)) - y;
		// Room is left for the controls in the corners. On a phone the cards stay readable and the board is panned.
		const k = clampK(Math.max(el.clientWidth < 600 ? 0.7 : 0.3, Math.min(1, (el.clientWidth - 48) / w, (el.clientHeight - 140) / h)));
		view = { k, x: (el.clientWidth - w * k) / 2 - x * k, y: (el.clientHeight - h * k) / 2 - y * k };
		if (w * k > el.clientWidth) view.x = 16 - x * k;
	}
	function arrange() {
		animate = true;
		pos = tidy();
		keep();
		fit();
		say('Arranged.');
		setTimeout(() => (animate = false), 320);
	}

	/** A card that took the focus is brought into view. */
	function reveal(name: string) {
		if (!el) return;
		const p = at(name);
		const [l, t] = [p.x * view.k + view.x, p.y * view.k + view.y];
		const [w, h] = [W * view.k, H * view.k];
		if (l < 8) view.x += 16 - l;
		else if (l + w > el.clientWidth - 8) view.x -= l + w - el.clientWidth + 16;
		if (t < 8) view.y += 16 - t;
		else if (t + h > el.clientHeight - 8) view.y -= t + h - el.clientHeight + 16;
	}

	// ---- pointers: drag a card, drag the ground, pinch ----------------------
	const pointers = new Map<number, P>();
	let start: { id: number; x: number; y: number; card: string; from: P; moved: boolean } | null = null;
	let pinch = 0;
	/** A drag ends with a click on the card's link: that click is not a wish to open it. */
	let swallow = false;
	const local = (e: { clientX: number; clientY: number }) => {
		const r = el!.getBoundingClientRect();
		return { x: e.clientX - r.left, y: e.clientY - r.top };
	};
	const spread = () => {
		const [a, b] = [...pointers.values()];
		return { d: Math.hypot(a.x - b.x, a.y - b.y), x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 };
	};
	let mid: P = { x: 0, y: 0 };

	function down(e: PointerEvent) {
		if (e.button !== 0 && e.pointerType === 'mouse' && e.button !== 1) return;
		const t = e.target as HTMLElement;
		if (t.closest('.hud, .dots')) return;
		swallow = false;
		pointers.set(e.pointerId, local(e));
		if (pointers.size === 2) {
			const s = spread();
			pinch = s.d;
			mid = s;
			start = null;
			dragging = '';
			return;
		}
		const card = e.button === 1 ? '' : (t.closest<HTMLElement>('[data-card]')?.dataset.card ?? '');
		start = { id: e.pointerId, ...local(e), card, from: card ? { ...at(card) } : { x: view.x, y: view.y }, moved: false };
		if (!card) el?.focus({ preventScroll: true });
		addEventListener('pointermove', move);
		addEventListener('pointerup', up);
		addEventListener('pointercancel', up);
	}
	function move(e: PointerEvent) {
		if (!pointers.has(e.pointerId)) return;
		pointers.set(e.pointerId, local(e));
		if (pointers.size === 2) {
			const s = spread();
			view.x += s.x - mid.x;
			view.y += s.y - mid.y;
			zoomAt(view.k * (s.d / (pinch || s.d)), s.x, s.y);
			pinch = s.d;
			mid = s;
			swallow = true;
			return;
		}
		if (!start || start.id !== e.pointerId) return;
		const p = local(e);
		const [dx, dy] = [p.x - start.x, p.y - start.y];
		if (!start.moved && Math.hypot(dx, dy) < (e.pointerType === 'touch' ? 8 : 4)) return;
		start.moved = true;
		if (start.card) {
			dragging = start.card;
			pos[start.card] = { x: start.from.x + dx / view.k, y: start.from.y + dy / view.k };
		} else {
			panning = true;
			view.x = start.from.x + dx;
			view.y = start.from.y + dy;
		}
	}
	function up(e: PointerEvent) {
		pointers.delete(e.pointerId);
		if (start?.id === e.pointerId) {
			if (start.moved) {
				swallow = true;
				if (start.card) keep();
			}
			start = null;
		}
		if (!pointers.size) {
			panning = false;
			dragging = '';
			removeEventListener('pointermove', move);
			removeEventListener('pointerup', up);
			removeEventListener('pointercancel', up);
		}
	}
	function clicked(e: MouseEvent) {
		if (!swallow) return;
		swallow = false;
		e.preventDefault();
		e.stopPropagation();
	}

	function context(e: MouseEvent) {
		const t = e.target as HTMLElement;
		if (t.closest('.hud')) return;
		e.preventDefault();
		const card = t.closest<HTMLElement>('[data-card]');
		// From the keyboard the event has no place of its own: the menu hangs under the card.
		const place = e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : (card ?? el!);
		if (card) return serviceMenu(card.dataset.card!, place, card.querySelector<HTMLElement>('[data-open]'));
		openMenu(
			'Canvas actions',
			[
				{ label: 'Create...', icon: 'plus', onpick: () => openMenu('Create', createEntries(), place instanceof HTMLElement ? place : { x: place.x, y: place.y }, el) },
				{ label: 'Arrange', icon: 'arrange', onpick: arrange },
				{ label: 'Fit to screen', icon: 'fit', onpick: fit }
			],
			place,
			el
		);
	}

	function cardKeys(name: string, e: KeyboardEvent) {
		const step = e.shiftKey ? 64 : 16;
		const d = { ArrowLeft: [-step, 0], ArrowRight: [step, 0], ArrowUp: [0, -step], ArrowDown: [0, step] }[e.key];
		if (!d || e.altKey || e.ctrlKey || e.metaKey) return;
		e.preventDefault();
		pos[name] = { x: at(name).x + d[0], y: at(name).y + d[1] };
		keep();
		reveal(name);
	}
	function keys(e: KeyboardEvent) {
		if (e.ctrlKey || e.metaKey || e.altKey) return;
		if (e.key === '+' || e.key === '=') zoomBy(1.2);
		else if (e.key === '-') zoomBy(1 / 1.2);
		else if (e.key === '0') fit();
		else if (e.target === el && e.key.startsWith('Arrow')) {
			view.x += e.key === 'ArrowLeft' ? 48 : e.key === 'ArrowRight' ? -48 : 0;
			view.y += e.key === 'ArrowUp' ? 48 : e.key === 'ArrowDown' ? -48 : 0;
		} else return;
		e.preventDefault();
	}

	onMount(() => {
		const root = el!;
		// Not passive: the page must not scroll or zoom when the wheel is used on the board.
		const wheel = (e: WheelEvent) => {
			e.preventDefault();
			const unit = e.deltaMode === 1 ? 16 : 1;
			if (e.ctrlKey || e.metaKey) {
				const p = local(e);
				const d = Math.max(-40, Math.min(40, e.deltaY * unit));
				zoomAt(view.k * Math.exp(-d * 0.006), p.x, p.y);
			} else {
				const sideways = e.shiftKey && !e.deltaX;
				view.x -= (sideways ? e.deltaY : e.deltaX) * unit;
				view.y -= (sideways ? 0 : e.deltaY) * unit;
			}
		};
		// Safari reports a trackpad pinch as gesture events.
		let base = 1;
		const gesture = (e: Event) => {
			e.preventDefault();
			const g = e as Event & { scale: number; clientX: number; clientY: number };
			if (e.type === 'gesturestart') base = view.k;
			else if (!pointers.size) zoomAt(base * g.scale, local(g).x, local(g).y);
		};
		root.addEventListener('wheel', wheel, { passive: false });
		root.addEventListener('gesturestart', gesture);
		root.addEventListener('gesturechange', gesture);

		// The board takes what is left of the window, so the page itself does not scroll.
		const size = () => {
			const below = document.querySelector<HTMLElement>('aside.status')?.offsetHeight ?? 0;
			const h = Math.max(360, innerHeight - (root.getBoundingClientRect().top + scrollY) - below);
			root.style.setProperty('height', `${h}px`);
		};
		size();
		addEventListener('resize', size);
		const late = new ResizeObserver(size);
		late.observe(document.body);
		void tick().then(fit);
		return () => {
			removeEventListener('resize', size);
			late.disconnect();
			removeEventListener('pointermove', move);
			removeEventListener('pointerup', up);
			removeEventListener('pointercancel', up);
		};
	});
	// A service that was just added is brought into view.
	let count = services().length;
	$effect(() => {
		const n = services().length;
		if (n > count) void tick().then(fit);
		count = n;
	});
	let shownEnv = shop.env;
	$effect(() => {
		if (shop.env === shownEnv) return;
		shownEnv = shop.env;
		pos = { ...tidy(), ...saved()[shop.env] };
		void tick().then(fit);
	});

	const usesText = (name: string) => {
		const u = links.filter((l) => l.from === name).map((l) => l.to);
		return u.length ? `Uses ${u.join(' and ')}.` : 'Uses no other service.';
	};
</script>

<!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions (the board is panned and zoomed from the keyboard) -->
<div
	class="canvas"
	class:panning
	class:dragging={!!dragging}
	role="application"
	aria-label="Canvas of {shop.name}. Tab reaches the services, arrow keys move them, plus, minus and 0 zoom."
	tabindex="0"
	data-canvas
	bind:this={el}
	style:background-position="{view.x}px {view.y}px"
	style:background-size="{20 * view.k}px {20 * view.k}px"
	onpointerdown={down}
	onclickcapture={clicked}
	oncontextmenu={context}
	onkeydown={keys}
>
	<div class="world" class:animate style:transform="translate({view.x}px, {view.y}px) scale({view.k})">
		{#each frames as f (f.name)}
			<div class="frame" class:alt={f.i % 2 === 1} style:transform="translate({f.x}px, {f.y}px)" style:width="{f.w}px" style:height="{f.h}px">
				<span><PIcon name="network" /> {f.name}{#if f.noInternet}, no internet{/if}</span>
			</div>
		{/each}
		<svg class="lines" aria-hidden="true" focusable="false">
			{#each links as l (`${l.from}>${l.to}`)}
				{@const c = line(l.from, l.to)}
				<g class:hot={hot === l.from || hot === l.to}><path d={c.d} /><circle cx={c.x} cy={c.y} r="4" /></g>
			{/each}
		</svg>
		<ul role="list">
			{#each services() as s (s.name)}
				<li
					data-card={s.name}
					class:lifted={dragging === s.name}
					class:failed={s.state === 'failed'}
					style:transform="translate({at(s.name).x}px, {at(s.name).y}px)"
					onpointerenter={() => (hot = s.name)}
					onpointerleave={() => (hot = '')}
					onfocusin={(e) => {
						hot = s.name;
						if ((e.target as Element).matches(':focus-visible')) reveal(s.name);
					}}
					onfocusout={() => (hot = '')}
				>
					<CardFace {s} describedby="uses-{s.name}" onkeydown={(e) => cardKeys(s.name, e)} />
					<span class="sr" id="uses-{s.name}">{usesText(s.name)}</span>
				</li>
			{/each}
		</ul>
	</div>

	{#if !services().length}<p class="empty">No services yet. Use Create to add the first one.</p>{/if}

	<div class="hud top">
		<label><input type="checkbox" role="switch" bind:checked={shop.showNetworks} /> Show networks</label>
	</div>
	<div class="hud left">
		<div class="box" role="group" aria-label="Zoom">
			<button type="button" onclick={() => zoomBy(1 / 1.2)} title="Zoom out"><PIcon name="minus" /><span class="sr">Zoom out</span></button>
			<button type="button" class="pct" onclick={() => el && zoomAt(1, el.clientWidth / 2, el.clientHeight / 2)} title="Zoom to 100 %">{Math.round(view.k * 100)} %</button>
			<button type="button" onclick={() => zoomBy(1.2)} title="Zoom in"><PIcon name="plus" /><span class="sr">Zoom in</span></button>
			<button type="button" onclick={fit} title="Fit to screen"><PIcon name="fit" /><span class="sr">Fit to screen</span></button>
		</div>
		<div class="box"><button type="button" class="word" onclick={arrange}><PIcon name="arrange" /> Arrange</button></div>
	</div>
	<p class="hud hint">
		<span class="mouse">Drag to move. Ctrl or ⌘ + scroll to zoom. Right click for actions.</span>
		<span class="touch">Drag to move. Pinch to zoom.</span>
	</p>
</div>

<style>
	.canvas {
		position: relative;
		min-height: 22.5rem;
		overflow: clip;
		background-color: var(--bg);
		background-image: radial-gradient(var(--line-2) 1px, transparent 1.5px);
		cursor: grab;
		touch-action: none;
		user-select: none;
		-webkit-user-select: none;
	}
	.canvas:focus-visible {
		outline-offset: -3px;
	}
	.panning,
	.dragging,
	.dragging li {
		cursor: grabbing;
	}
	.world {
		position: absolute;
		top: 0;
		left: 0;
		transform-origin: 0 0;
	}
	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li {
		position: absolute;
		top: 0;
		left: 0;
		width: 248px;
		height: 156px;
		padding: 0.75rem 0.875rem;
		border: 1px solid var(--line-2);
		border-radius: 0.75rem;
		background: var(--surface);
		cursor: grab;
	}
	li:hover,
	li:focus-within {
		border-color: var(--field);
	}
	li.failed {
		border-color: var(--red);
	}
	li.lifted {
		z-index: 2;
		border-color: var(--text);
	}
	li :global(a) {
		cursor: inherit;
	}
	.animate li,
	.animate .frame,
	.world.animate {
		transition: transform 0.3s ease;
	}
	.lines {
		position: absolute;
		top: 0;
		left: 0;
		width: 1px;
		height: 1px;
		overflow: visible;
		pointer-events: none;
	}
	.lines path,
	.lines circle {
		fill: none;
		stroke: var(--field);
		stroke-width: 1.5;
	}
	.lines path {
		stroke-dasharray: 5 4;
	}
	.lines circle {
		fill: var(--bg);
	}
	.lines .hot path,
	.lines .hot circle {
		stroke: var(--text);
		stroke-width: 2;
	}
	.frame {
		position: absolute;
		top: 0;
		left: 0;
		border: 1px solid var(--field);
		border-radius: 1.125rem;
		pointer-events: none;
	}
	.frame.alt {
		border-style: dashed;
	}
	.frame span {
		position: absolute;
		top: 0.375rem;
		left: 0.875rem;
		display: flex;
		align-items: center;
		gap: 0.375rem;
		color: var(--muted);
		font-size: 0.8125rem;
		font-weight: 600;
		white-space: nowrap;
	}
	.frame.alt span {
		left: auto;
		right: 0.875rem;
	}
	.empty {
		position: absolute;
		inset: 45% 1rem auto;
		text-align: center;
		color: var(--muted);
	}
	.hud {
		position: absolute;
		z-index: 3;
		cursor: default;
	}
	.top {
		top: 0.875rem;
		right: 1rem;
	}
	.top label {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--target);
		padding: 0 0.75rem;
		border: 1px solid var(--line-2);
		border-radius: 0.5rem;
		background: var(--surface);
		font-weight: 550;
		cursor: pointer;
	}
	.top input {
		width: 1rem;
		height: 1rem;
		margin: 0;
	}
	.left {
		bottom: 1rem;
		left: 1rem;
		display: flex;
		gap: 0.5rem;
	}
	.box {
		display: flex;
		border: 1px solid var(--line-2);
		border-radius: 0.625rem;
		background: var(--surface);
		padding: 0.1875rem;
	}
	.box button {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.5rem;
		padding: 0 0.5rem;
		border: 0;
		background: none;
		white-space: nowrap;
	}
	.box button:hover {
		background: var(--surface-2);
	}
	.box .pct {
		min-width: 3.75rem;
		font-variant-numeric: tabular-nums;
	}
	.box .word {
		padding: 0 0.75rem;
	}
	.hint {
		right: 1rem;
		bottom: 1rem;
		margin: 0;
		color: var(--faint);
		font-size: 0.8125rem;
		line-height: var(--target);
		pointer-events: none;
	}
	.touch {
		display: none;
	}
	@media (pointer: coarse), (max-width: 56.24rem) {
		.mouse {
			display: none;
		}
		.touch {
			display: inline;
		}
	}
	@media (max-width: 75rem) {
		.hint {
			top: 1.25rem;
			bottom: auto;
			right: auto;
			left: 1rem;
			line-height: 1.4;
			max-width: calc(100% - 13rem);
		}
	}
	@media (forced-colors: active) {
		.canvas {
			background-image: none;
		}
	}
</style>
