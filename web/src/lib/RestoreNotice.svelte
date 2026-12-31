<script lang="ts">
	// After a restore, administrators are told the result on every page until they close it (plan 0054 D7).
	import { onMount } from 'svelte';
	import { runAction } from './api';
	import StatusIcon from './StatusIcon.svelte';
	import type { RestoreStatus } from './restore';

	const KEY = 'sd-restore-seen';
	let last: NonNullable<RestoreStatus['last']> | undefined = $state();
	/** Blocked storage remembers nothing: the result is then still told. */
	const seen = () => {
		try {
			return localStorage.getItem(KEY);
		} catch {
			return null;
		}
	};
	onMount(() => {
		void runAction<RestoreStatus>('state.restore_status')
			.then((s) => {
				if (s.last && (s.last.phase === 'done' || s.last.phase === 'returned') && seen() !== s.last.id) last = s.last;
			})
			.catch(() => {});
	});
	function close() {
		try {
			if (last) localStorage.setItem(KEY, last.id);
		} catch {
			// Blocked: the notice comes again on the next load.
		}
		last = undefined;
		document.getElementById('main')?.focus();
	}
</script>

{#if last}
	<aside class="restored" aria-label="Restore result" data-testid="restore-notice">
		<p>
			<StatusIcon name={last.phase === 'returned' ? 'warn' : 'info'} />
			{last.phase === 'returned' ? 'A restore did not finish. ServerDock is as it was before.' : last.kind === 'back' ? 'ServerDock went back to how it was before the restore.' : 'ServerDock was restored from a backup.'}
		</p>
		<a class="button" href="/settings/backups/restore">Check your apps</a>
		<button type="button" onclick={close}>Close</button>
	</aside>
{/if}

<style>
	.restored {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem 0.75rem;
		padding: 0.75rem 1.5rem;
		border-bottom: 1px solid var(--line);
		background: var(--surface-soft);
	}
	p {
		flex: 1 1 16rem;
		margin: 0;
		font-weight: 600;
	}
</style>
