<script lang="ts">
	// The one-time code (plan 0025 D8): ONE real input, laid over six drawn cells in two groups of three. Typing, paste and
	// SMS or password-manager autofill all go through the one input, so a screen reader reads one labelled field. The cells are
	// decoration (aria-hidden). Nothing is sent from here: the page decides when (Verify, never automatically).
	import { normaliseCode } from './otp';

	type Props = {
		id: string;
		label: string;
		value: string;
		invalid?: boolean;
		/** Ids of the paragraphs that describe the field (the hint, and the error). */
		describedby?: string;
		el?: HTMLInputElement;
	};
	let { id, label, value = $bindable(), invalid = false, describedby, el = $bindable() }: Props = $props();
	let focused = $state(false);
	/** The active cell: where the next digit goes, or the last cell when the code is full. */
	const active = $derived(Math.min(value.length, 5));
	function input(e: Event & { currentTarget: HTMLInputElement }) {
		value = normaliseCode(e.currentTarget.value);
		e.currentTarget.value = value;
	}
	/** The drawn cells have no caret of their own: keep the real one at the end, so a tap or Tab never lands mid-code. */
	function toEnd(e: Event & { currentTarget: HTMLInputElement }) {
		const n = e.currentTarget.value.length;
		e.currentTarget.setSelectionRange(n, n);
	}
</script>

<div class="field">
	<label for={id} class="center">{label}</label>
	<div class="otp" class:bad={invalid}>
		<input
			bind:this={el}
			{id}
			{value}
			oninput={input}
			onfocus={(e) => {
				focused = true;
				toEnd(e);
			}}
			onclick={toEnd}
			onblur={() => (focused = false)}
			inputmode="numeric"
			autocomplete="one-time-code"
			spellcheck="false"
			aria-describedby={describedby}
			aria-invalid={invalid ? 'true' : undefined}
		/>
		{#each [0, 3] as start (start)}
			<span class="grp" aria-hidden="true">
				{#each [0, 1, 2] as k (k)}
					<span class="cell" class:filled={start + k < value.length} class:cur={focused && start + k === active}>{value[start + k] ?? ''}</span>
				{/each}
			</span>
		{/each}
	</div>
</div>

<style>
	.otp {
		position: relative;
		display: flex;
		justify-content: center;
		gap: 0.75rem;
		max-width: 100%;
	}
	/* The drawn cells sit after the input and are positioned, so they paint above it: without this a click on a cell hit
	   the cell, not the input, and only the gaps between cells focused the field. */
	.grp {
		pointer-events: none;
		display: flex;
		gap: 0.375rem;
		flex: 1 1 0;
		justify-content: center;
		min-width: 0;
	}
	/* The real input covers the cells and is invisible; 16 px keeps iOS from zooming on focus. The cell draws the focus ring. */
	.otp input {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		min-height: 0;
		padding: 0;
		opacity: 0;
		font-size: 16px;
		cursor: text;
	}
	.cell {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: center;
		flex: 1 1 0;
		min-width: 0;
		max-width: 3rem;
		width: 3rem;
		height: 3.5rem;
		border: 1.5px solid var(--field);
		border-radius: 0.5rem;
		background: var(--surface);
		color: var(--text);
		font: 600 1.75rem/1 var(--font);
		font-variant-numeric: tabular-nums;
	}
	.cell.filled {
		border-color: var(--text);
	}
	.cell.cur {
		border-color: var(--accent-mark);
		box-shadow: 0 0 0 2px var(--accent-mark);
	}
	.cell.cur::after {
		content: '';
		width: 2px;
		height: 1.75rem;
		border-radius: 1px;
		background: var(--text);
	}
	@media (prefers-reduced-motion: no-preference) {
		.cell.cur::after {
			animation: caret 1.1s steps(1) infinite;
		}
	}
	@keyframes caret {
		50% {
			opacity: 0;
		}
	}
	.bad .cell {
		border-color: var(--red);
	}
	@media (max-width: 22.5rem) {
		.cell {
			width: auto;
			height: 3.25rem;
			font-size: 1.5rem;
		}
		.otp {
			gap: 0.5rem;
		}
	}
	@media (forced-colors: active) {
		.cell {
			border-color: CanvasText;
		}
		.cell.cur {
			box-shadow: none;
			outline: 2px solid Highlight;
			outline-offset: 1px;
		}
		.cell.cur::after {
			background: CanvasText;
		}
	}
</style>
