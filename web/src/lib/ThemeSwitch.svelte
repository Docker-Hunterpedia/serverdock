<script lang="ts">
	// The theme choice of this browser (plan 0020 D4): System (the default) follows the OS, Light and Dark force one.
	// It is kept in localStorage['sd-theme'] ("light" or "dark"; System removes the key). Every access is in
	// try/catch: with blocked storage the choice still applies to this page, it is just not remembered.
	import { onMount } from 'svelte';

	type Choice = 'system' | 'light' | 'dark';
	const choices: { value: Choice; label: string }[] = [
		{ value: 'system', label: 'System' },
		{ value: 'light', label: 'Light' },
		{ value: 'dark', label: 'Dark' }
	];

	let choice: Choice = $state('system');

	onMount(() => {
		const t = document.documentElement.dataset.theme;
		choice = t === 'light' || t === 'dark' ? t : 'system';
	});

	function pick(c: Choice) {
		choice = c;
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

<fieldset class="theme">
	<legend>Theme</legend>
	<div class="seg">
		{#each choices as c (c.value)}
			<label class:on={choice === c.value}><input type="radio" name="theme" value={c.value} checked={choice === c.value} onchange={() => pick(c.value)} />{c.label}</label>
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
		padding: 0 0.5rem 0.375rem;
		float: left;
		width: 100%;
	}
	.seg {
		display: grid;
		grid-template-columns: repeat(3, 1fr);
		gap: 0.25rem;
		clear: both;
	}
	label {
		display: flex;
		align-items: center;
		justify-content: center;
		min-height: var(--target);
		border: 1px solid var(--field);
		border-radius: 0.5625rem;
		font-size: 0.8125rem;
		color: var(--muted);
		position: relative;
	}
	label.on {
		border: 2px solid var(--text);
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
	}
	label:has(input:focus-visible) {
		outline: var(--focus-width) solid var(--focus);
		outline-offset: 2px;
	}
	@media (forced-colors: active) {
		label.on {
			border-color: Highlight;
		}
	}
</style>
