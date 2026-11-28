import { defineConfig, passthroughImageService } from 'astro/config';
import { REPO } from './src/config.ts';
import { DOC_PATTERNS } from './src/docs.config.ts';
import { REPO_ROOT, publishedMap } from './src/lib/docs.mjs';
import { rewriteLinksPlugin } from './src/lib/rewrite-links.mjs';
import { docsHastPlugin, taskMarksPlugin } from './src/lib/docs-plugins.mjs';

// Docs are rendered by Astro's own Markdown pipeline (Sätteri). Its plugins are added here,
// in an integration, because the pipeline's factory (@astrojs/markdown-satteri) is a
// dependency of astro, not of this site: this adds no package. See plan 0014, step 3 record.
const docsPipeline = {
	name: 'serverdock-docs-pipeline',
	hooks: {
		'astro:config:setup': ({ config }) => {
			const o = config.markdown?.processor?.options;
			if (!o || !Array.isArray(o.mdastPlugins) || !Array.isArray(o.hastPlugins) || !o.features) {
				throw new Error('serverdock-docs-pipeline: this Astro version no longer exposes markdown.processor.options (mdastPlugins, hastPlugins, features) to integrations; the docs plugins cannot be added. See plan 0014, step 3 record.');
			}
			o.mdastPlugins.push(rewriteLinksPlugin({ repoRoot: REPO_ROOT, published: publishedMap(REPO_ROOT, DOC_PATTERNS), repo: REPO }));
			o.mdastPlugins.push(() => taskMarksPlugin());
			o.hastPlugins.push(docsHastPlugin);
			o.features.smartPunctuation = false; // keep the docs' text exactly as written (and GitHub-style heading ids)
		},
	},
};

// Static output, no client islands, no image processing (so `sharp` never runs).
export default defineConfig({
	site: 'https://serverdock.oday-bakkour.com',
	output: 'static',
	trailingSlash: 'always',
	build: { inlineStylesheets: 'never', format: 'directory' },
	image: { service: passthroughImageService() },
	devToolbar: { enabled: false },
	markdown: { syntaxHighlight: 'prism' },
	integrations: [docsPipeline],
});
