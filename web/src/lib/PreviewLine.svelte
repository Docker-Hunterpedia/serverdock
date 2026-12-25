<script lang="ts">
	// The line at the top of a preview's project (plan 0045): what it is a preview of and when it is deleted, with the
	// pull request and the original. Read once when the service's page opens.
	import { onDestroy, untrack } from 'svelte';
	import { runAction } from './api';
	import { isAdmin } from './me.svelte';
	import { previewsPath, pullLink, type Preview, type PreviewSettings } from './previews';
	import { absolute } from './time';

	/** Shown only when the list says that `project` is the preview of pull request `number`: a person can name an environment "pr-12" too. */
	let { base, number, project }: { base: string; number: number; project: string } = $props();

	let preview: Preview | undefined = $state();
	let settings: PreviewSettings | undefined = $state();
	const ctrl = new AbortController();
	onDestroy(() => ctrl.abort());
	$effect(() => {
		const of = base;
		const n = number;
		const own = project;
		preview = settings = undefined;
		void runAction<{ previews: Preview[] }>('previews.list', { project: of }, ctrl.signal).then(
			(o) => (preview = o.previews.find((p) => p.number === n && p.preview === own)),
			() => {}
		);
		if (untrack(isAdmin))
			void runAction<PreviewSettings>('previews.settings_get', { project: of }, ctrl.signal).then(
				(s) => (settings = s),
				() => {}
			);
	});
	const pull = $derived(pullLink(settings, number));
</script>

{#if preview}
	<p class="banner" data-testid="preview-line">
		Preview of <a href={previewsPath(base)}>{base}</a>, pull request {number}{preview.fork ? ', from a fork or a bot' : ''}.{preview.state === 'removing' ? ' It is being removed now.' : preview.state !== 'closed' ? ` Deleted on ${absolute(preview.expires_at)}, or when the pull request is closed.` : ''} A new commit overwrites what is changed here by hand.
		{#if pull}<a href={pull} target="_blank" rel="noopener noreferrer">Pull request {number}<span class="sr"> (opens another site)</span></a>{/if}
	</p>
{/if}
