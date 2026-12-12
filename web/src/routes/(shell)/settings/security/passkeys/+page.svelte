<script lang="ts">
	// Settings > Security > Passkeys (plan 0013): the list, and "Add a passkey…" which opens a dialog.
	import { getContext } from 'svelte';
	import PasskeysSection from '../../../../../lib/PasskeysSection.svelte';
	import type { SecView } from '../../../../../lib/secview.svelte';
	const view = getContext<SecView>('sec');
</script>

<PasskeysSection onstatus={(m) => (view.status = m)} onerror={(e) => (view.begin(), view.handle(e))} />
