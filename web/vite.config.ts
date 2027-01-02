import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vite';
import { readFileSync } from 'node:fs';
import type { Plugin } from 'vite';
import { xtermWithoutInlineStyle } from './vite-xterm-csp.ts';

// SvelteKit 3 reads its configuration from here (there is no svelte.config.js).
//
// A single-page app: every route falls back to index.html, which the Go server
// embeds (ADR 0005). Pre-compression is done by scripts/compress.mjs (gzip -9 next
// to each .js and .css) so the server can serve the files as they are. The server
// sets the CSP from the hashes of index.html's inline scripts (internal/api/spa.go):
// no CSP meta tag and no 'unsafe-inline'.
//
// version.name is embedded in the app (and so in the Go binary). SvelteKit's default is the build's
// timestamp, which would make two builds of one commit differ; the release build sets SD_WEB_VERSION
// to the commit id (build/release-inner.sh), and any other build gets the fixed word 'dev'.
// pollInterval stays at SvelteKit's default.
//
// cssHash: the class that scopes a component's styles is in every element it styles, and random
// letters do not compress. Five characters instead of Svelte's 'svelte-' and up to seven save about
// 2 KB of the budget.
const config = {
	compilerOptions: { cssHash: ({ hash, css }: { hash: (s: string) => string; css: string }) => 's' + hash(css).slice(0, 5) },
	version: { name: process.env.SD_WEB_VERSION ?? 'dev' },
	adapter: adapter({ pages: 'build', assets: 'build', fallback: 'index.html', precompress: false, strict: true })
};

// `make dev` serves Vite over HTTPS with a throwaway self-signed certificate (paths
// in VITE_DEV_KEY and VITE_DEV_CERT) and proxies /api to the server's HTTPS port.
// changeOrigin stays false: the Host header the browser sent (localhost:5173)
// reaches the server, and the browser's Origin (https://localhost:5173) equals
// https:// + Host, so the server's Origin rule is never loosened for development.
const key = process.env.VITE_DEV_KEY;
const cert = process.env.VITE_DEV_CERT;
const target = process.env.VITE_DEV_API ?? 'https://localhost:8443';

// SvelteKit's route announcer (an aria-live element in its root component) carries
// an inline style attribute, which our CSP (style-src 'self', no 'unsafe-inline')
// blocks: the announced title would show on screen. This plugin swaps the attribute
// for a class styled in src/app.css. It fails the build when the pinned SvelteKit's
// markup changes, so an upgrade cannot silently reintroduce the violation.
const ANNOUNCER_STYLE =
	'style="position: absolute; left: 0; top: 0; clip: rect(0 0 0 0); clip-path: inset(50%); overflow: hidden; white-space: nowrap; width: 1px; height: 1px"';
function announcerWithoutInlineStyle(): Plugin {
	return {
		name: 'serverdock-announcer-csp',
		enforce: 'pre',
		transform(code, id) {
			if (!id.replaceAll('\\', '/').endsWith('@sveltejs/kit/src/runtime/components/root.svelte')) return;
			if (!code.includes(ANNOUNCER_STYLE)) {
				throw new Error("SvelteKit's route announcer markup changed: update announcerWithoutInlineStyle() in vite.config.ts");
			}
			return { code: code.replace(ANNOUNCER_STYLE, 'class="sd-announcer"'), map: null };
		}
	};
}

// One shared chunk for the panel's own library (src/lib) modules that two or more route
// chunks use. Left to itself Rolldown made a chunk for nearly every shared module (Alerts,
// Field, Card, api, ...): about 40 files, most under 2 KB, each compressed on its own and each
// adding an import line to every page that uses it. Together they compress far better, which
// cut about 9 KB of gzip from the embedded total (size gate, plan 0016 R5). Only src/lib modules
// go in the lib group (includeDependenciesRecursively: false keeps the Svelte and SvelteKit runtime out of
// it), so the first load (index.html's preloads) does not grow. The cost, which is not small: the chunk is 91.1 KB of gzip
// (2026-12-26; about 57 KB when the group was made) and nearly every page imports it, so the first signed-in page fetches it
// on top of the 46 KB first load. Once; the browser caches it.
// It was three routes until the December 2026 dashboard clean-up; two took the total from 346.5 to 340.6 KB (77 files
// instead of 90) and the first load from 45.4 to 45.2 KB. Modules used by one route stay in or next to that route.
//
// The vendor group (plan 0037) does the same for the Svelte and SvelteKit modules that two or more chunks use: the total went from
// 354.9 to 350.8 KB and the first load from 45.2 to 43.6 KB, with 7 shared chunks instead of 14. SvelteKit's payload.js and entry.js
// stay out: payload.js must run before any other module, and with it inside the group the error pages did not show (shell.spec.ts
// covers them). For the same files, gzip on the CI's x64 machines gives about 1 KB more than on an arm64 Mac: leave that much room
// under the limit.
//
// src/lib/leave.ts and frozen.ts stay out too: the root layout imports them, and in the group they would put the whole shared
// chunk in the first load (45.7 -> 134.7 KB).
//
// src/lib/terminal and @xterm/ stay out of both groups (plan 0047): xterm.js loads only where a terminal is used.
//
// includeDependenciesRecursively
// needs preserveEntrySignatures other than SvelteKit's 'strict'; 'allow-extension' lets a route
// chunk export more than SvelteKit reads, which SvelteKit ignores. The client build only.
const clientChunks = {
	preserveEntrySignatures: 'allow-extension' as const,
	output: {
		codeSplitting: {
			groups: [
				// The protection screens' modules (plan 0040): in a chunk of their own, so that the other signed-in pages do not load it.
				{ name: 'guard', test: /\/src\/lib\/(Guard[A-Za-z]*\.svelte|guard(rules|form\.svelte)?\.ts|CfLookup\.svelte|Cut\.svelte)/, priority: 1, minShareCount: 2, includeDependenciesRecursively: false },
				{ name: 'lib', test: /\/src\/lib\/(?!terminal\/|(leave|frozen)\.ts)/, minShareCount: 2, includeDependenciesRecursively: false },
				{ name: 'vendor', test: /\/node_modules\/(?!@xterm\/)(?!.*\/runtime\/client\/(payload|entry)\.js)/, minShareCount: 2, includeDependenciesRecursively: false }
			]
		}
	}
};

export default defineConfig({
	plugins: [announcerWithoutInlineStyle(), xtermWithoutInlineStyle(), sveltekit(config)],
	environments: { client: { build: { rolldownOptions: clientChunks } } },
	server: {
		https: key && cert ? { key: readFileSync(key), cert: readFileSync(cert) } : undefined,
		proxy: { '/api': { target, secure: false, changeOrigin: false, ws: true } }
	}
});
