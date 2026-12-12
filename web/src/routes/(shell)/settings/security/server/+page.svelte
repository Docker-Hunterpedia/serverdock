<script lang="ts">
	// Settings > Security > This server (mockup 02): the panel certificate's fingerprint and dates, and when the admin was
	// created. The fingerprint is what to compare when the browser asks you to trust a self-signed certificate.
	import { getContext } from 'svelte';
	import type { SecView } from '../../../../../lib/secview.svelte';
	import { absolute } from '../../../../../lib/time';
	const view = getContext<SecView>('sec');
	const info = $derived(view.info);
	const cert = $derived(view.cert);
</script>

{#if info && cert}
	<section aria-labelledby="panel-heading">
		<h2 id="panel-heading" tabindex="-1">This server</h2>
		<dl class="srows">
			<div><dt>Panel certificate fingerprint (SHA-256)</dt><dd><code id="fingerprint">{cert.fingerprint}</code></dd></div>
			<div><dt>Certificate created</dt><dd>{absolute(cert.created)}</dd></div>
			<div><dt>Certificate expires</dt><dd>{absolute(cert.not_after)}</dd></div>
			<div>
				<dt>Admin created</dt>
				<dd id="admin-created">{info.admin_created_from || info.admin_created_at ? `Admin created from ${info.admin_created_from || 'an unknown address'} at ${absolute(info.admin_created_at)}` : 'Not recorded'}</dd>
			</div>
		</dl>
	</section>
{/if}

<style>
	h2:focus {
		outline: none;
	}
</style>
