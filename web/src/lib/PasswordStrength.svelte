<script lang="ts">
	// The meter and the rules under a new password (setup and joining). The field points at pw-strength and pw-rules.
	import { passwordStrength } from './password';
	import StatusIcon from './StatusIcon.svelte';
	let { password, username }: { password: string; username: string } = $props();
	const strength = $derived(passwordStrength(password, username));
</script>

	<div class="strength" aria-hidden="true">
		{#each [1, 2, 3, 4] as n (n)}<i class={{ on: strength.segments >= n }}></i>{/each}
	</div>
	<p class="hint" id="pw-strength">{#if strength.count}<b>{strength.word}:</b> {strength.count} {strength.count === 1 ? 'character' : 'characters'}.{' '}{/if}A few ordinary words work well.</p>
	<ul class="rules" role="list" id="pw-rules" aria-label="Password rules">
		{#each strength.rules as r (r.text)}
			<li class={{ met: r.met }}>
				{#if r.met}<StatusIcon name="ok" />{:else}<span class="g" aria-hidden="true">○</span>{/if}
				{r.text} <span class="s">{r.met ? 'Met' : 'Not yet'}</span>
			</li>
		{/each}
	</ul>
	<p class="hint">No other rules.</p>

<style>
	.strength {
		display: grid;
		grid-template-columns: repeat(4, 1fr);
		gap: 4px;
		margin-top: 0.5rem;
	}
	.strength i {
		height: 6px;
		border-radius: 3px;
		background: var(--bg);
		border: 1px solid var(--muted);
	}
	.strength i.on {
		background: var(--text);
		border-color: var(--text);
	}
	.rules {
		list-style: none;
		padding: 0;
		display: grid;
		gap: 0.25rem;
	}
	.rules li {
		display: flex;
		gap: 0.5rem;
		align-items: center;
	}
	.rules .g {
		width: 1rem;
		text-align: center;
	}
	.rules .s {
		margin-left: auto;
		font-weight: 600;
	}
</style>
