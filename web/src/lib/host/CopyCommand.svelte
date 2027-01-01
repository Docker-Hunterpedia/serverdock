<script lang="ts">
	// A command for the server, shown with a button that copies it (plan 0060 D7).
	import { copyText } from '../copy';

	let { say, text }: { say: string; text: string } = $props();
	let said = $state('');
	async function copy() {
		said = '';
		said = (await copyText(text)) ? 'Copied.' : 'Could not copy it. Select the text instead.';
	}
</script>

<div class="cmd">
	<p>{say}</p>
	<p><code>{text}</code></p>
	<button type="button" onclick={copy}>Copy command</button>
	<span role="status">{said}</span>
</div>

<style>
	.cmd {
		margin: 0 0 0.875rem;
	}
	.cmd p {
		margin: 0 0 0.375rem;
	}
	code {
		overflow-wrap: anywhere;
		user-select: all;
	}
</style>
