<script lang="ts">
	// The theme choice of this browser (plan 0020 D4): System (the default) follows the OS, Light and Dark force one.
	// It is kept in localStorage['sd-theme'] ("light" or "dark"; System removes the key). Every access is in
	// try/catch: with blocked storage the choice still applies to this page, it is just not remembered.
	// It is a small icon pill (stacked in the collapsed rail); each choice's word stays for screen readers and as its hover title.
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
	const BAR = { light: '#f4f4f5', dark: '#000000' };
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

<fieldset class={['theme', { compact }]}>
	<legend class="sr">Theme</legend>
	<div class="seg">
		{#each choices as c (c.value)}
			<label class={{ on: choice === c.value }} title={compact ? undefined : c.label} data-tip={compact ? c.label : undefined}
				><input type="radio" name="theme" value={c.value} checked={choice === c.value} onchange={() => pick(c.value)} /><Icon name={c.icon} /><span class="sr">{c.label}</span></label
			>
		{/each}
	</div>
</fieldset>

<style>
	/* A small icon pill; the words stay for screen readers and in the hover title. */
	.theme {
		border: 0;
		border-radius: 0;
		background: none;
		margin: 0;
		padding: 0;
		min-width: 0;
	}
	.seg {
		display: inline-flex;
		gap: 0.125rem;
		padding: 0.125rem;
		border: 1px solid var(--line-2);
		border-radius: 999px;
		background: var(--surface);
	}
	.compact {
		display: grid;
		justify-content: center;
	}
	.compact .seg {
		flex-direction: column;
	}
	/* Small with a mouse, a full target by touch. The chosen one is filled and outlined, so it never relies on colour alone. */
	label {
		display: grid;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		border: 1px solid transparent;
		border-radius: 999px;
		color: var(--muted);
		position: relative;
		cursor: pointer;
	}
	@media (pointer: coarse) {
		label {
			width: var(--target);
			height: var(--target);
		}
	}
	.seg :global(.icon) {
		width: 0.9375rem;
		height: 0.9375rem;
	}
	label:hover {
		color: var(--text);
		background: var(--surface-2);
	}
	label.on {
		border-color: var(--field);
		color: var(--text);
		background: var(--surface-2);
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
			transition: background-color 0.15s, color 0.15s, border-color 0.15s;
		}
	}
	@media (forced-colors: active) {
		label.on {
			border: 2px solid Highlight;
		}
	}
</style>
