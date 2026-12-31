<script lang="ts">
	// For somebody who cannot sign in after a restore (plan 0054 D5). Shown on the signed-out and sign-in screens of the tab
	// that asked for the restore, until it has signed in.
	import CommandLines from './CommandLines.svelte';
	import { GO_BACK_LINES, SENT_BACK } from './restore';

	let { since }: { /** When the backup was made, '' when it is not known, or SENT_BACK. */ since: string } = $props();
	const back = $derived(since === SENT_BACK);
</script>

<div data-testid="restore-help">
	<p><strong>Cannot sign in?</strong> Use the password you had {back ? 'before the restore' : since ? `on ${since}` : 'when the backup was made'}.</p>
	<p>{back ? 'Or undo going back.' : 'Or go back to how ServerDock was before the restore.'} On the server, run:</p>
	<CommandLines lines={GO_BACK_LINES} />
</div>
