<script lang="ts">
	// The ServerDock "D". Drawn with currentColor (plan 0016 D3) so it follows the theme and forced colours.
	// Decoration: the name next to it is the text. `big` is the 40 px mark of the sign-in card (plan 0025 D6).
	let { big = false }: { big?: boolean } = $props();
</script>

<svg class={['logo', { big }]} viewBox="150 28 242 268" aria-hidden="true" focusable="false">
	<path
		d="M174 38H258C332 38 382 89 382 162C382 235 332 286 258 286H174L208 245H255C305 245 335 211 335 162C335 113 305 79 255 79H208Z"
		fill="currentColor"
	/>
	<path d="M160 145H262L246 179H160Z" fill="currentColor" />
</svg>

<style>
	.logo {
		width: 1.625rem;
		height: 1.625rem;
		flex: none;
	}
	.big {
		width: 2.5rem;
		height: 2.5rem;
	}
</style>
