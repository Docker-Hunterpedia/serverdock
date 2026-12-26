<script lang="ts">
	// On a form for something new: when the chosen project has several environments, the environment is chosen by its
	// name. What is chosen is its project, so the project field shows it.
	import { PRODUCTION, isPreview, type ProjectRef } from './environments';
	let { projects, project = $bindable(), id }: { projects: ProjectRef[]; project: string; id: string } = $props();
	const chosen = $derived(projects.find((p) => p.name === project.trim()));
	const base = $derived(chosen && !isPreview(chosen.environment) ? chosen.environment_of || chosen.name : '');
	const family = $derived(base ? projects.filter((p) => (p.name === base || p.environment_of === base) && !isPreview(p.environment)) : []);
</script>

{#if family.length > 1}
	<div class="field">
		<label for={id}>Environment</label>
		<select {id} value={project.trim()} onchange={(e) => (project = e.currentTarget.value)}>
			{#each family as p (p.name)}<option value={p.name}>{p.environment || PRODUCTION} ({p.name})</option>{/each}
		</select>
	</div>
{/if}
