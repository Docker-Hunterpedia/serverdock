// The demo's build of the dashboard: the app's own vite.config.ts, unchanged, with one plugin in front that puts the demo's
// layer first in src/hooks.client.ts. Run by demo/build.mjs, in a temporary copy of web/.
import { defineConfig } from 'vite';
import type { Plugin } from 'vite';
import app from '../vite.config.ts';

function demoLayer(): Plugin {
	return {
		name: 'serverdock-demo-layer',
		enforce: 'pre',
		transform(code, id) {
			const file = id.replaceAll('\\', '/');
			// The logos are plain files here. A page that asks for them differently shows the first letters.
			if (file.endsWith('/src/lib/AppIcon.svelte')) return { code: code.replace('/api/v1/templates/{encodeURIComponent(id)}/logo', '/logos/{encodeURIComponent(id)}.webp'), map: null };
			if (!file.endsWith('/src/hooks.client.ts')) return;
			return { code: `import '../demo/install.ts';\n${code}`, map: null };
		}
	};
}

// The demo's code in a chunk of its own, so that its size can be held (gates.mjs).
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const config = app as any;
config.environments?.client?.build?.rolldownOptions?.output?.codeSplitting?.groups.push({ name: 'sd-demo', test: /\/demo\/[^/]+\.(mjs|ts)$/, priority: 10 });

export default defineConfig({
	...config,
	define: { ...config.define, __SD_DEMO_VERSION__: JSON.stringify(process.env.SD_DEMO_VERSION ?? '0.0.0') },
	plugins: [demoLayer(), ...config.plugins]
});
