<script lang="ts">
	import ProjectPreviews from '../../../../../lib/ProjectPreviews.svelte';
	import { getProject } from '../../../../../lib/project.svelte';

	const ctx = getProject();
	// Previews belong to the production project, also when one of its environments is open.
	const project = $derived(ctx.ref?.environment_of || ctx.project);
</script>

{#key project}<ProjectPreviews {project} />{/key}
