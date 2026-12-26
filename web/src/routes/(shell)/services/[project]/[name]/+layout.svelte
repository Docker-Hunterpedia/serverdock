<script lang="ts">
	// An app that is only kept (plan 0046) has no domain pages and no move page: their addresses
	// lead to General, which says why. The tabs are handled by the (service) layout.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { getService, isKept, servicePath } from '../../../../../lib/services';

	let { children } = $props();

	const gone = $derived(/\[name\]\/(domains|move)(\/|$)/.exec(page.route.id ?? '')?.[1]);
	const ref = $derived(`${page.params.project}/${page.params.name}`);
	/** The service that was read and is not kept: its pages are shown. */
	let cleared = $state('');

	$effect(() => {
		const of = ref;
		const what = gone === 'move' ? 'Move' : 'Domains';
		if (!gone || cleared === of) return;
		const c = new AbortController();
		getService(of, c.signal).then(
			(s) => {
				if (c.signal.aborted) return;
				if (isKept(s)) void goto(servicePath(s), { replace: true, state: { gone: what } });
				else cleared = of;
			},
			// The page reads it too, and says what is wrong.
			() => !c.signal.aborted && (cleared = of)
		);
		return () => c.abort();
	});
</script>

{#if !gone || cleared === ref}{@render children()}{/if}
