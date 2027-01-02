<script lang="ts">
	// The board of a project (plan 0051 D2): cards that can be dragged or moved with keys or the menu, a ground that pans
	// and zooms, and lines from each service to those it uses. Everything moves by transforms. No graph library.
	// Plan 0053 adds its network frames as a second layer under the lines.
	import { onDestroy, onMount, tick, untrack } from 'svelte';
	import CardFace from './CardFace.svelte';
	import ConfirmDialog from './ConfirmDialog.svelte';
	import Icon from './Icon.svelte';
	import type { MenuEntry } from './MenuButton.svelte';
	import { ApiError, runAction } from './api';
	import { CARD_H, CARD_W, place, type Point } from './canvaslayout';
	import { hasFailed } from './gridfilter';
	import { openMenu } from './menupop.svelte';
	import type { ProjectCtx } from './project.svelte';
	import { loadErrorMessage, mutationMessage, type Service } from './services';

	let { ctx, create }: { ctx: ProjectCtx; create: MenuEntry[] } = $props();

	// ---- places ------------------------------------------------------------
	let moved = $state.raw(new Map<string, Point>());
	let dragging = $state('');
	const saved = $derived(new Map([...(ctx.positions ?? []).map((p) => [p.service, { x: p.x, y: p.y }] as const), ...moved]));
	let size = $state<Record<string, { w: number; h: number }>>({});
	// Larger text makes larger cards: the places ServerDock picks leave room for the largest of them.
	const cell = $derived({ w: Math.max(CARD_W, ...Object.values(size).map((c) => c.w)), h: Math.max(CARD_H, ...Object.values(size).map((c) => c.h)) });
	/** The board on the screen, less what fit() leaves free. Set when the window's size is first known and changes. */
	let room = $state.raw<{ w: number; h: number }>();
	const pos = $derived(place(ctx.list.map((s) => s.name), ctx.links, saved, dragging, cell, room));
	const at = (name: string): Point => pos.get(name) ?? { x: 0, y: 0 };
	const sizeOf = (name: string) => size[name] ?? { w: CARD_W, h: CARD_H };
	/** The layout is never changed inside an observer's callback: Safari reports that as an error of the page. */
	const nextFrame = (f: () => void) => {
		let frame = 0;
		const later = () => {
			frame ||= requestAnimationFrame(() => {
				frame = 0;
				f();
			});
		};
		return [later, () => cancelAnimationFrame(frame)] as const;
	};
	const measure = (name: string) => (el: HTMLElement) => {
		const [later, stop] = nextFrame(() => (size[name] = { w: el.offsetWidth, h: el.offsetHeight }));
		const ro = new ResizeObserver(later);
		ro.observe(el);
		return () => {
			ro.disconnect();
			stop();
		};
	};

	// The cards are in the page in reading order (by place), so Tab goes across the board. The order is taken when
	// the services change and after Arrange, not on each move: a card that has focus must not be moved in the page.
	let arranged = $state(0);
	const names = $derived(ctx.list.map((s) => s.name).join('/'));
	const order = $derived.by(() => {
		void arranged;
		const all = names ? names.split('/') : [];
		return untrack(() => all.toSorted((a, b) => at(a).x - at(b).x || at(a).y - at(b).y));
	});
	const cards = $derived(order.map((n) => ctx.list.find((s) => s.name === n)).filter((s) => !!s));

	let said = $state('');
	let failed = $state('');
	const unsaved = new Set<string>();
	let timer: ReturnType<typeof setTimeout> | undefined;
	async function save() {
		clearTimeout(timer);
		if (!unsaved.size) return;
		const names = [...unsaved];
		unsaved.clear();
		const positions = names.slice(0, 100).map((n) => ({ service: n, x: Math.round(at(n).x), y: Math.round(at(n).y) }));
		const sent = new Map(names.map((n) => [n, moved.get(n)]));
		// Once the server has answered, its places count again, also a move made elsewhere later.
		const settle = () => (moved = new Map([...moved].filter(([n, p]) => !sent.has(n) || sent.get(n) !== p || unsaved.has(n))));
		try {
			await runAction('projects.layout_set', { project: ctx.project, positions });
			ctx.positions = [...(ctx.positions ?? []).filter((p) => !sent.has(p.service)), ...positions];
			settle();
			failed = '';
		} catch (e) {
			settle();
			if (!(e instanceof ApiError) || (await loadErrorMessage(e)) === undefined) return;
			failed = `The new place was not saved: ${mutationMessage(e)}`;
		}
	}
	/** Saved when a drag ends, and a second after the last arrow key. */
	function put(name: string, p: Point, wait: number) {
		const limit = (v: number) => Math.max(-10000, Math.min(10000, v));
		moved = new Map(moved).set(name, { x: limit(p.x), y: limit(p.y) });
		unsaved.add(name);
		clearTimeout(timer);
		if (wait >= 0) timer = setTimeout(save, wait);
	}
	onDestroy(() => void save());

	let confirmDialog: ConfirmDialog | undefined = $state();
	async function arrange() {
		const ok = await confirmDialog?.ask({
			title: 'Arrange the cards?',
			lines: ['Every card goes to the place ServerDock picks, for everyone who sees this project. The places saved now are forgotten.'],
			confirm: 'Arrange'
		});
		if (!ok) return;
		unsaved.clear();
		clearTimeout(timer);
		try {
			await runAction('projects.layout_set', { project: ctx.project, arrange: true });
			ctx.positions = [];
			moved = new Map();
			failed = '';
			arranged++;
			said = 'Arranged.';
			fit();
		} catch (e) {
			if (e instanceof ApiError && (await loadErrorMessage(e)) !== undefined) failed = `The cards were not arranged: ${mutationMessage(e)}`;
		}
	}

	// ---- the lines ---------------------------------------------------------
	let hot = $state('');
	const links = $derived(ctx.links.filter((l) => l.from !== l.to && pos.has(l.from) && pos.has(l.to)));
	function line(from: string, to: string) {
		const [a, b, as, bs] = [at(from), at(to), sizeOf(from), sizeOf(to)];
		if (Math.abs(b.x - a.x) > as.w + 24) {
			const right = b.x > a.x;
			const x1 = a.x + (right ? as.w : 0);
			const x2 = b.x + (right ? -5 : bs.w + 5);
			const [y1, y2] = [a.y + as.h / 2, b.y + bs.h / 2];
			const bend = (x2 - x1) / 2;
			return { d: `M${x1} ${y1}C${x1 + bend} ${y1} ${x2 - bend} ${y2} ${x2} ${y2}`, x: x2, y: y2 };
		}
		const down = b.y > a.y;
		const [x1, x2] = [a.x + as.w / 2, b.x + bs.w / 2];
		const y1 = a.y + (down ? as.h : 0);
		const y2 = b.y + (down ? -5 : bs.h + 5);
		const bend = (y2 - y1) / 2;
		return { d: `M${x1} ${y1}C${x1} ${y1 + bend} ${x2} ${y2 - bend} ${x2} ${y2}`, x: x2, y: y2 };
	}
	const usesOf = (name: string) => links.filter((l) => l.from === name);

	// ---- the view ----------------------------------------------------------
	let el: HTMLElement | undefined = $state();
	let view = $state({ x: 0, y: 0, k: 1 });
	let panning = $state(false);
	const clampK = (k: number) => Math.min(2, Math.max(0.3, k));
	function zoomAt(k: number, px: number, py: number) {
		const next = clampK(k);
		const f = next / view.k;
		view = { x: px - (px - view.x) * f, y: py - (py - view.y) * f, k: next };
	}
	const zoomBy = (f: number) => el && zoomAt(view.k * f, el.clientWidth / 2, el.clientHeight / 2);
	function fit() {
		if (!el || !ctx.list.length) return;
		const boxes = ctx.list.map((s) => ({ ...at(s.name), ...sizeOf(s.name) }));
		const x = Math.min(...boxes.map((b) => b.x));
		const y = Math.min(...boxes.map((b) => b.y));
		const w = Math.max(...boxes.map((b) => b.x + b.w)) - x;
		const h = Math.max(...boxes.map((b) => b.y + b.h)) - y;
		// Room is left for the controls in the corners. On a phone the cards stay readable and the board is panned.
		const k = clampK(Math.max(el.clientWidth < 600 ? 0.7 : 0.3, Math.min(1, (el.clientWidth - 48) / w, (el.clientHeight - 140 - topRoom()) / h)));
		view = { k, x: (el.clientWidth - w * k) / 2 - x * k, y: (el.clientHeight + topRoom() - h * k) / 2 - y * k };
		if (w * k > el.clientWidth) view.x = 16 - x * k;
		if (h * k > el.clientHeight - topRoom()) view.y = 16 + topRoom() - y * k;
	}
	let controls: HTMLElement | undefined = $state();
	/** The height the zoom and Arrange buttons take: they wrap into rows on a narrow window. */
	const bottomRoom = () => (controls?.offsetHeight ?? 48) + 24;
	let hint: HTMLElement | undefined = $state();
	/** On a narrow window the hint lies over the top of the board, not in a corner. */
	const topRoom = () => (hint && matchMedia('(max-width: 75rem)').matches ? hint.offsetHeight + 12 : 0);
	/** A card that took the focus is brought into view. */
	function reveal(name: string) {
		if (!el) return;
		const p = at(name);
		const s = sizeOf(name);
		const [l, t, w, h] = [p.x * view.k + view.x, p.y * view.k + view.y, s.w * view.k, s.h * view.k];
		if (l < 8) view.x += 16 - l;
		else if (l + w > el.clientWidth - 8) view.x -= l + w - el.clientWidth + 16;
		if (t < 8 + topRoom()) view.y += 16 + topRoom() - t;
		// The zoom and Arrange buttons lie over the bottom of the board.
		else if (t + h > el.clientHeight - bottomRoom()) view.y -= t + h - el.clientHeight + bottomRoom() + 8;
	}
	// Fit once the cards are there, and again when a service appears.
	let count = 0;
	$effect(() => {
		const n = ctx.list.length;
		if (!el) return;
		untrack(() => {
			if (n > count) requestAnimationFrame(fit);
			count = n;
		});
	});

	// ---- pointers: drag a card, drag the ground, pinch ----------------------
	const pointers = new Map<number, Point>();
	let start: { id: number; x: number; y: number; card: string; from: Point; moved: boolean } | null = null;
	let pinch = 0;
	let mid: Point = { x: 0, y: 0 };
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
	function down(e: PointerEvent) {
		if (e.button !== 0 && e.button !== 1) return;
		const t = e.target as HTMLElement;
		if (t.closest('.hud, .dots')) return;
		swallow = false;
		pointers.set(e.pointerId, local(e));
		if (pointers.size === 2) {
			const s = spread();
			[pinch, mid, start, dragging] = [s.d, s, null, ''];
			return;
		}
		const card = e.button === 1 ? '' : (t.closest<HTMLElement>('[data-service]')?.dataset.service ?? '');
		start = { id: e.pointerId, ...local(e), card, from: card ? at(card) : { x: view.x, y: view.y }, moved: false };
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
			[pinch, mid, swallow] = [s.d, s, true];
			return;
		}
		if (!start || start.id !== e.pointerId) return;
		const p = local(e);
		const [dx, dy] = [p.x - start.x, p.y - start.y];
		if (!start.moved && Math.hypot(dx, dy) < (e.pointerType === 'touch' ? 8 : 4)) return;
		start.moved = true;
		if (start.card) {
			dragging = start.card;
			put(start.card, { x: start.from.x + dx / view.k, y: start.from.y + dy / view.k }, -1);
		} else {
			panning = true;
			view.x = start.from.x + dx;
			view.y = start.from.y + dy;
		}
	}
	function stopListening() {
		removeEventListener('pointermove', move);
		removeEventListener('pointerup', up);
		removeEventListener('pointercancel', up);
	}
	function up(e: PointerEvent) {
		pointers.delete(e.pointerId);
		if (start?.id === e.pointerId) {
			if (start.moved) {
				swallow = true;
				if (start.card) void save();
			}
			start = null;
		}
		if (!pointers.size) {
			panning = false;
			dragging = '';
			stopListening();
		}
	}
	function clicked(e: MouseEvent) {
		if (!swallow) return;
		swallow = false;
		e.preventDefault();
		e.stopPropagation();
	}

	// ---- menus and keys ------------------------------------------------------
	const STEPS = { left: [-64, 0], right: [64, 0], up: [0, -64], down: [0, 64] } as const;
	function step(name: string, by: readonly [number, number], wait: number) {
		put(name, { x: at(name).x + by[0], y: at(name).y + by[1] }, wait);
		reveal(name);
		const way = by[0] < 0 ? 'left' : by[0] > 0 ? 'right' : by[1] < 0 ? 'up' : 'down';
		// Emptied first: the same words twice in a row are read once.
		said = '';
		void tick().then(() => (said = `${name} moved ${way}.`));
	}
	/** The card's menu also moves it, for a pointer that cannot drag (WCAG 2.5.7). */
	const menu = (s: Service): MenuEntry[] => [
		...ctx.menu!(s),
		'separator',
		...(['left', 'right', 'up', 'down'] as const).map((d) => ({ label: `Move ${d}`, onpick: () => step(s.name, STEPS[d], 0) }))
	];
	function context(e: MouseEvent) {
		const t = e.target as HTMLElement;
		if (t.closest('.hud')) return;
		e.preventDefault();
		const card = t.closest<HTMLElement>('[data-service]');
		// From the keyboard the event has no place of its own: the menu hangs under the card.
		const where = e.clientX || e.clientY ? { x: e.clientX, y: e.clientY } : (card ?? el!);
		const s = ctx.list.find((x) => x.name === card?.dataset.service);
		if (s) return openMenu(`Actions for ${s.name}`, menu(s), where, card!.querySelector<HTMLElement>('[data-open]'));
		const sub: MenuEntry[] = create.length ? [{ label: 'Create...', icon: 'plus', onpick: () => openMenu('Create', create, where, el) }] : [];
		openMenu('Canvas actions', [...sub, { label: 'Arrange', icon: 'arrange', onpick: arrange }, { label: 'Fit to screen', icon: 'fit', onpick: fit }], where, el);
	}
	function cardKeys(name: string, e: KeyboardEvent) {
		const d = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
		if (!d || e.altKey || e.ctrlKey || e.metaKey) return;
		e.preventDefault();
		const by = e.shiftKey ? 64 : 16;
		step(name, [d[0] * by, d[1] * by], 1000);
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
				zoomAt(view.k * Math.exp(-Math.max(-40, Math.min(40, e.deltaY * unit)) * 0.006), p.x, p.y);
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

		// The board takes what is left of the window, so the page does not scroll. A zoomed or lying window keeps
		// some of the page above it.
		let window_ = '';
		const size = () => {
			const below = document.querySelector<HTMLElement>('aside.status')?.offsetHeight ?? 0;
			const least = Math.min(360, innerHeight * 0.8);
			root.style.height = `${Math.max(least, innerHeight - (root.getBoundingClientRect().top + scrollY) - below)}px`;
			// Only another window rearranges: a message above the board must not move the cards.
			if (window_ === `${root.clientWidth}x${innerHeight}`) return;
			window_ = `${root.clientWidth}x${innerHeight}`;
			const was = JSON.stringify([...pos]);
			room = { w: root.clientWidth - 48, h: root.clientHeight - 140 - topRoom() };
			if (was === JSON.stringify([...pos])) return;
			if (!root.contains(document.activeElement)) arranged++;
			if (count) fit();
		};
		size();
		addEventListener('resize', size);
		const [later, stop] = nextFrame(size);
		const late = new ResizeObserver(later);
		late.observe(document.body);
		return () => {
			removeEventListener('resize', size);
			late.disconnect();
			stop();
			stopListening();
		};
	});
</script>

<ConfirmDialog bind:this={confirmDialog} />
<p class="sr" role="status">{said}</p>
{#if failed}<p class="banner" role="alert">{failed}</p>{/if}

<!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions (the board is panned and zoomed from the keyboard) -->
<div
	class={['canvas', { panning, dragging: !!dragging, below: !!(ctx.status || ctx.error) }]}
	role="group"
	aria-label="Canvas of {ctx.project}. Tab reaches the services, arrow keys move them, plus, minus and 0 zoom."
	tabindex="0"
	data-testid="project-map"
	data-canvas
	bind:this={el}
	style:background-position="{view.x}px {view.y}px"
	style:background-size="{20 * view.k}px {20 * view.k}px"
	onpointerdown={down}
	onclickcapture={clicked}
	oncontextmenu={context}
	onkeydown={keys}
>
	<div class="world" style:transform="translate({view.x}px, {view.y}px) scale({view.k})">
		<svg class="lines" aria-hidden="true" focusable="false">
			{#each links as l (`${l.from}>${l.to}`)}
				{const c = $derived(line(l.from, l.to))}
				<g class={{ hot: hot === l.from || hot === l.to }}><path d={c.d} /><circle cx={c.x} cy={c.y} r="4" /></g>
			{/each}
		</svg>
		<ul role="list">
			{#each cards as s (s.service)}
				<li
					data-service={s.name}
					class={{ lifted: dragging === s.name, failed: hasFailed(s) }}
					style:transform="translate({at(s.name).x}px, {at(s.name).y}px)"
					{@attach measure(s.name)}
					onpointerenter={() => (hot = s.name)}
					onpointerleave={() => (hot = '')}
					onfocusin={(e) => {
						hot = s.name;
						if ((e.target as Element).matches(':focus-visible')) reveal(s.name);
					}}
					onfocusout={() => (hot = '')}
				>
					<CardFace {s} uses={usesOf(s.name)} quiet now={ctx.loadedAt} {menu} onkeydown={(e) => cardKeys(s.name, e)} />
				</li>
			{/each}
		</ul>
	</div>

	<div class="hud left" bind:this={controls}>
		<div class="box" role="group" aria-label="Zoom">
			<button type="button" onclick={() => zoomBy(1 / 1.2)} title="Zoom out"><span aria-hidden="true">−</span><span class="sr">Zoom out</span></button>
			<button type="button" class="pct" onclick={() => el && zoomAt(1, el.clientWidth / 2, el.clientHeight / 2)} title="Zoom to 100 %" aria-label="{Math.round(view.k * 100)} %, set zoom to 100 %">{Math.round(view.k * 100)} %</button>
			<button type="button" onclick={() => zoomBy(1.2)} title="Zoom in"><Icon name="plus" /><span class="sr">Zoom in</span></button>
			<button type="button" onclick={fit} title="Fit to screen"><Icon name="fit" /><span class="sr">Fit to screen</span></button>
		</div>
		<div class="box"><button type="button" class="word" onclick={arrange}><Icon name="arrange" /> Arrange</button></div>
	</div>
	<p class="hud hint" bind:this={hint}>
		{#if ctx.linksFailed}The connections between the services could not be read.{:else if links.length || ctx.unread.length}<span class={{ 'read-from': !ctx.unread.length }}>Lines are read from each app's variables.</span>{#if ctx.unread.length}{' '}Not known for {ctx.unread.join(', ')}.{/if}{/if}
		<span class="mouse">Drag to move. Ctrl or ⌘ + scroll to zoom. Right click or Shift+F10 for actions. Arrow keys move a focused card.</span>
		<span class="touch">Drag to move. Pinch to zoom. Use ⋯ for actions.</span>
	</p>
</div>

<style>
	/* The board runs to the edges of the window's content area. */
	:global(.page:has(#main [data-canvas])) {
		max-width: none;
	}
	.canvas {
		position: relative;
		min-height: min(22.5rem, 80dvh);
		margin: -0.875rem -1.375rem -1.5rem; /* the page's own padding: never over the panel's border */
		border-radius: 0 0 0.6875rem 0.6875rem;
		overflow: clip;
		background-color: var(--canvas);
		background-image: radial-gradient(var(--line-2) 1px, transparent 1.5px);
		cursor: grab;
		touch-action: none;
		user-select: none;
		-webkit-user-select: none;
	}
	/* Under a message the board does not run up to the tabs: it would cover the message's edge. */
	.canvas.below {
		margin-top: 0;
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
		width: 17rem;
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
	.hud {
		position: absolute;
		z-index: 3;
		cursor: default;
	}
	.left {
		left: 0.75rem;
		bottom: 0.75rem;
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		max-width: calc(100% - 1.5rem);
		pointer-events: none; /* only the boxes take a tap: in two rows, the free room beside them lies over the cards */
	}
	.box {
		pointer-events: auto;
		display: flex;
		flex-wrap: wrap;
		border: 1px solid var(--field);
		border-radius: 0.625rem;
		background: var(--surface);
	}
	.box button {
		min-width: var(--target);
		min-height: var(--target);
		border: 0;
		background: none;
	}
	.box button:hover {
		background: var(--surface-2);
	}
	.pct {
		font-variant-numeric: tabular-nums;
	}
	.word {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		padding: 0 0.75rem;
	}
	.hint {
		right: 1rem;
		bottom: 0.75rem;
		max-width: min(34rem, 45%);
		margin: 0;
		background: var(--canvas);
		color: var(--faint);
		font-size: 0.8125rem;
		text-align: right;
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
			top: 0.75rem;
			bottom: auto;
			right: auto;
			left: 1rem;
			max-width: calc(100% - 2rem);
			text-align: left;
		}
	}
	@media (max-width: 56.24rem) {
		.canvas {
			margin: -0.875rem calc(-1 * min(1rem, 5vw)) -2rem;
			border-radius: 0;
		}
	}
	@media (forced-colors: active) {
		.canvas {
			background-image: none;
		}
	}
	/* A phone: one line, so that the hint does not cover the first cards. What could not be read is still said. */
	@media (max-width: 56.24rem) {
		.read-from {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
		}
	}
</style>
