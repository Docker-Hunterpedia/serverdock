// The environment of every test server (server.ts). A leaf file with no imports, so a plain node test can check it.

/** Nothing listens here: a request that would leave the machine fails at once and reaches no one. */
const CLOSED = 'http://127.0.0.1:9';
/** Never proxied: this machine and private networks (Pebble, the local registry, containers). */
const LOCAL = 'localhost,127.0.0.0/8,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16';

/**
 * What a test server runs with: the caller's environment, its proxies replaced by a closed port, then `extra`.
 * It stops the clients that honour a proxy: ACME (Let's Encrypt), the update check and Go's default transport. The
 * ones that set Proxy: nil (domain checks, notifications, registry, S3 and others) dial directly all the same.
 */
export function serverEnv(base: Record<string, string | undefined>, extra: Record<string, string> = {}): Record<string, string | undefined> {
	const env = { ...base };
	for (const name of ['HTTP_PROXY', 'HTTPS_PROXY', 'ALL_PROXY']) env[name] = env[name.toLowerCase()] = CLOSED;
	env.NO_PROXY = env.no_proxy = LOCAL;
	return { ...env, ...extra };
}
