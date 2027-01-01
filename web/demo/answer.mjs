// answer(method, path, headers, body) gives the status and the JSON of one request. No Node and no browser code: the public
// demo calls it inside the page (install.ts), and `npm run demo` calls it from a small Node server (scripts/demo-api.mjs).
import { createData } from './data.mjs';
import { createPageReads } from './data-pages.mjs';
import { createPlays } from './play.mjs';
import { PLAYING, REFUSED } from './lists.mjs';

export const NOTHING_CHANGED = 'This is the demo: nothing was changed.';
export const NO_SAMPLE = 'The demo has no sample for this page.';
export const NO_TERMINAL = 'The terminal is not in the demo.';
/** What `npm run demo` says, as it always did. */
const LOCAL_REFUSED = 'This is the demo with sample data: nothing was changed.';

const ok = (body, delay) => ({ status: 200, body, ...(delay ? { delay } : {}) });
const no = (status, code, message) => ({ status, body: { error: { code, message } } });
const notFound = () => no(404, 'not_found', 'Not found.');

/** `local` is `npm run demo`: its jobs pretend as the sample data does, and nothing plays. */
export function createDemo({ version = '0.3.0', now = Date.now, ufw = false, local = false } = {}) {
	const data = createData({ version, now, ufw });
	const reads = { ...createPageReads(data), ...data.READS };
	const plays = local ? undefined : createPlays(data, reads);
	const { SERVICES, find } = data;
	const project = (name) => SERVICES.some((s) => s.project === name);

	/** A request that names a service, a project or a server the demo does not have. */
	function unknown(name, b) {
		if (typeof b.service === 'string' && !name.startsWith('host.') && !find(b.service)) return true;
		if (typeof b.project === 'string' && /^(projects|environments|previews)\./.test(name) && !project(b.project)) return true;
		if (name.startsWith('servers.') || name === 'tunnel.status') {
			const server = b.name ?? b.server;
			if (server !== undefined && server !== '' && server !== 'local' && server !== 'web1') return true;
		}
		return false;
	}

	function action(name, headers, b) {
		const dry = Object.keys(headers).some((h) => h.toLowerCase() === 'sd-dry-run');
		if (plays) {
			plays.settle();
			if (PLAYING.has(name)) return unknown(name, b) ? notFound() : plays.run(name, b, dry);
			if (REFUSED.has(name)) return no(409, 'demo', /^(host\.)?terminal[._]/.test(name) ? NO_TERMINAL : NOTHING_CHANGED);
		}
		if (!Object.hasOwn(reads, name)) return local ? no(409, 'demo', LOCAL_REFUSED) : no(404, 'demo_no_sample', NO_SAMPLE);
		if (unknown(name, b)) return notFound();
		const data = reads[name](b);
		return data === undefined || data === null ? notFound() : ok({ data, audit: 'not_audited' });
	}

	function route(method, path, headers, b) {
		if (path === '/api/v1/auth/session') return ok({ user: { id: 1, username: 'admin' }, csrf: 'demo', public_id: 'demo' });
		if (path === '/api/v1/setup/status') return ok({ setup_required: false, passkey_sign_in: !!local, server_time: data.ago(0) });
		const name = path.match(/^\/api\/v1\/actions\/([\w.]+)$/)?.[1];
		if (name) return method === 'POST' ? action(name, headers, b) : no(405, 'method_not_allowed', 'Use POST.');
		if (!local && method === 'POST') {
			if (path === '/api/v1/auth/logout') return ok({});
			if (/^\/api\/v1\/(auth|join|setup|reset)\//.test(path)) return no(409, 'demo', NOTHING_CHANGED);
		}
		return no(404, 'not_found', `The demo has no answer for ${path}.`);
	}

	return {
		reads,
		answer(method, path, headers = {}, body = {}) {
			try {
				return route(method, String(path).split(/[?#]/)[0], headers, body && typeof body === 'object' ? body : {});
			} catch {
				// A request the samples cannot answer must not end the demo.
				return no(500, 'demo_error', 'The demo could not answer this request.');
			}
		}
	};
}
