// The server's domain headings start with a glyph (internal/domains/copy.go). The panel maps the three that are status
// marks to the icons (plan 0025 D4, M5); any other glyph stays text. A leaf file with no runtime imports, so a plain
// node test can load it. This is the only file in web/src where a triangle may appear.
import type { IconName, Mark } from './mark';

const HEADING_ICONS: Record<string, IconName> = { '▲': 'warn', '✕': 'error', '●': 'ok' };
/** These codes read as errors, not warnings, in the heading mapping (the proxy or the certificate store failed). */
export const ERROR_CODES = new Set(['proxy_config_failed', 'cert_key_lost', 'cert_put_refused']);

/** Splits "▲ Let's Encrypt couldn't connect" into the icon (or glyph) and the words. The words are always text. */
export function splitHeading(heading: string, code?: string): Mark {
	const m = /^(\S+)\s+(.*)$/s.exec(heading.trim());
	// "Served by a wildcard" is the one heading with no glyph (internal/deploy/domainactions.go).
	if (!m || m[1] === 'Served') return { symbol: '', word: heading.trim() };
	const icon = Object.hasOwn(HEADING_ICONS, m[1]) ? HEADING_ICONS[m[1]] : undefined;
	if (!icon) return { symbol: m[1], word: m[2] };
	return { icon: code !== undefined && ERROR_CODES.has(code) ? 'error' : icon, word: m[2] };
}

