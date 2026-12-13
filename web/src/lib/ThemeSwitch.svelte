<script lang="ts">
	// The theme choice of this browser (plan 0020 D4): System (the default) follows the OS, Light and Dark force one.
	// It is kept in localStorage['sd-theme'] ("light" or "dark"; System removes the key). Every access is in
	// try/catch: with blocked storage the choice still applies to this page, it is just not remembered.
	// Compact (the collapsed sidebar rail) stacks the three choices as icons; their words stay for screen readers.
	import Icon from './Icon.svelte';
	type Choice = 'system' | 'light' | 'dark';
	let { compact = false }: { compact?: boolean } = $props();
	const choices: { value: Choice; label: string; icon: 'monitor' | 'sun' | 'moon' }[] = [
		{ value: 'system', label: 'System', icon: 'monitor' },
		{ value: 'light', label: 'Light', icon: 'sun' },
		{ value: 'dark', label: 'Dark', icon: 'moon' }
	];

	// The page's own script has already set data-theme from storage before this runs.
	const current = (): Choice => {
		const t = document.documentElement.dataset.theme;
		return t === 'light' || t === 'dark' ? t : 'system';
	};
	let choice: Choice = $state(current());

	// The browser bar colour follows the choice: both theme-color metas get the forced colour, System restores its own.
	const BAR = { light: '#f5f7fa', dark: '#090d12' };
	function paintBar(c: Choice) {
		for (const m of document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')) {
			const own = m.getAttribute('media')?.includes('dark') ? BAR.dark : BAR.light;
			m.content = c === 'system' ? own : BAR[c];
		}
	}

	paintBar(current());

	function pick(c: Choice) {
		choice = c;
		paintBar(c);
		const root = document.documentElement;
		if (c === 'system') delete root.dataset.theme;
		else root.dataset.theme = c;
		try {
			if (c === 'system') localStorage.removeItem('sd-theme');
			else localStorage.setItem('sd-theme', c);
		} catch {
			/* blocked storage: applied now, not remembered */
		}
	}
</script>

<fieldset class="theme" class:compact>
	<legend class:sr={compact}>Theme</legend>
	<div class="seg">
		{#each choices as c (c.value)}
			<label class:on={choice === c.value} data-tip={compact ? c.label : undefined}
				><input type="radio" name="theme" value={c.value} checked={choice === c.value} onchange={() => pick(c.value)} /><Icon name={c.icon} /><span class:sr={compact}>{c.label}</span></label
			>
		{/each}
	</div>
</fieldset>

<style>
	.theme {
		border: 0;
		border-top: 1px solid var(--line);
		margin: 0 0 0.75rem;
		padding: 0.75rem 0 0;
		min-width: 0;
	}
	legend {
		font-size: 0.8125rem;
		color: var(--muted);
		padding: 0 0.25rem 0.375rem;
		float: left;
		width: 100%;
	}
	/* One pill with three segments; the chosen one is raised and outlined, so it never relies on colour alone. */
	.seg {
		display: grid;
		grid-template-columns: repeat(3, 1fr);
		gap: 0.125rem;
		padding: 0.1875rem;
		border: 1px solid var(--field);
		border-radius: 0.75rem;
		background: var(--surface-2);
		clear: both;
	}
	.compact .seg {
		grid-template-columns: 1fr;
	}
	label {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 0.125rem;
		min-height: var(--target);
		border: 2px solid transparent;
		border-radius: 0.5625rem;
		font-size: 0.75rem;
		color: var(--muted);
		position: relative;
		cursor: pointer;
	}
	label:hover {
		color: var(--text);
	}
	label.on {
		border-color: var(--text);
		color: var(--text);
		font-weight: 700;
		background: var(--surface);
	}
	input {
		position: absolute;
		opacity: 0;
		inset: 0;
		width: 100%;
		height: 100%;
		margin: 0;
		pointer-events: none; /* the label takes the click and passes it on */
	}
	label:has(input:focus-visible) {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	@media (prefers-reduced-motion: no-preference) {
		label {
			transition: background-color 0.15s, color 0.15s;
		}
	}
	@media (forced-colors: active) {
		label.on {
			border-color: Highlight;
		}
	}
</style>
