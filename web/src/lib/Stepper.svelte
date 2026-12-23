<script lang="ts">
	// The setup wizard's progress (plan 0025 D8): an ordered list in a labelled nav, not links. `aria-current="step"` marks
	// the current step; "done", "current step" and "optional" are words for screen readers; state never relies on colour.
	type Step = { label: string; optional?: boolean };
	let { steps, current, label = 'Setup progress' }: { steps: Step[]; current: number; label?: string } = $props();
</script>

<nav aria-label={label}>
	<ol class="steps" role="list">
		{#each steps as s, i (s.label)}
			<li class:done={i < current} class:opt={s.optional} aria-current={i === current ? 'step' : undefined}>
				<span class="n" aria-hidden="true">{i < current ? '✓' : i + 1}</span>
				<span class="t">{s.label}{#if s.optional}{' '}<span class="opt-word">(optional)</span>{/if}<span class="sr">{i < current ? ', done' : i === current ? ', current step' : ''}</span></span>
			</li>
		{/each}
	</ol>
</nav>
<p class="eyebrow">Step {current + 1} of {steps.length}</p>

<style>
	.steps {
		list-style: none;
		display: grid;
		/* One column a step: setup has six, joining has three. */
		grid-auto-flow: column;
		grid-auto-columns: minmax(0, 1fr);
		margin: 0 0 1.25rem;
		padding: 0 0 1rem;
		border-bottom: 1px solid var(--line);
	}
	li {
		position: relative;
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 0.375rem;
		text-align: center;
		font-size: 0.75rem;
		line-height: 1.25;
		color: var(--muted);
		min-width: 0;
		overflow-wrap: anywhere;
	}
	li + li::before {
		content: '';
		position: absolute;
		top: 14px;
		right: calc(50% + 18px);
		width: calc(100% - 36px);
		border-top: 2px solid var(--line);
	}
	li.done + li::before {
		border-top-color: var(--text);
	}
	.n {
		width: 30px;
		height: 30px;
		border-radius: 50%;
		border: 1.5px solid var(--muted);
		display: grid;
		place-items: center;
		font-weight: 700;
		font-size: 0.8125rem;
		background: var(--bg);
		color: var(--text);
	}
	li.done .n {
		background: var(--accent);
		border-color: var(--accent-border);
		color: var(--on-accent);
	}
	li[aria-current] .n {
		border: 3px solid var(--text);
	}
	li[aria-current],
	li.done {
		color: var(--text);
	}
	li[aria-current] .t {
		font-weight: 700;
	}
	li.opt .n {
		border-style: dashed;
	}
	.eyebrow {
		/* Above a centred heading. */
		text-align: center;
		margin: 0;
		font-size: 0.8125rem;
		font-weight: 600;
		color: var(--muted);
	}
	/* On a phone six labels do not fit at 12 px: only the current step shows its words; the others keep them for screen readers. */
	@media (max-width: 30rem) {
		li:not([aria-current]) .t {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
		}
		li:not([aria-current]) .t :global(.sr) {
			position: static;
		}
	}
</style>
