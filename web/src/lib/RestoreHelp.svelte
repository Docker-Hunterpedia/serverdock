<script lang="ts">
	// For somebody who cannot sign in after a restore (plan 0054 D5). Shown on the signed-out and sign-in screens of the tab
	// that asked for the restore, until it has signed in.
	import CommandLines from './CommandLines.svelte';
	import { GO_BACK_LINES } from './restore';

	let { since }: { /** When the backup was made, or '' when it is not known. */ since: string } = $props();
</script>

<div data-testid="restore-help">
	<p><strong>Cannot sign in?</strong> Use the password you had {since ? `on ${since}` : 'when the backup was made'}.</p>
	<p>Or go back to how ServerDock was before the restore. On the server, run:</p>
	<CommandLines lines={GO_BACK_LINES} />
</div>
