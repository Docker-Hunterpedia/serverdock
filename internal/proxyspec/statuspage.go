package proxyspec

import (
	"crypto/sha256"
	"encoding/base64"
)

// The one style sheet of a status page (plan 0063, D7). The page has no other: no script, no
// picture, no font from anywhere and no style attribute, so the policy below names this sheet by
// its hash and allows nothing else. It is here because the control plane writes the page, the
// proxy sends the policy, and the panel's preview needs the same hash.
const StatusStyle = `:root{color-scheme:light dark;--fg:#1a1d21;--bg:#fff;--dim:#545b64;--line:#c9ced6;--up:#106b32;--down:#a8141c;--odd:#7a4f00;--none:#8a919b}
@media (prefers-color-scheme:dark){:root{--fg:#e8eaed;--bg:#14171a;--dim:#a9b0b9;--line:#3a4048;--up:#5fd38a;--down:#ff8a8f;--odd:#e8b64c;--none:#6b737d}}
body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.5 system-ui,sans-serif}
main{max-width:44rem;margin:0 auto;padding:1.5rem 1rem 3rem}
h1{font-size:1.5rem;margin:0 0 .25rem}
h2{font-size:1.15rem;margin:2rem 0 .5rem}
h3{font-size:1rem;margin:1rem 0 .25rem}
p{margin:.25rem 0;overflow-wrap:anywhere}
ul{list-style:none;margin:0;padding:0}
li{border-top:1px solid var(--line);padding:.75rem 0;overflow-wrap:anywhere}
.dim{color:var(--dim);font-size:.875rem}
.sum{font-size:1.2rem;font-weight:600;border:2px solid var(--line);border-radius:.5rem;padding:.75rem 1rem;margin:1rem 0}
.row{display:flex;flex-wrap:wrap;justify-content:space-between;gap:.5rem}
.up{color:var(--up)}
.down{color:var(--down)}
.odd{color:var(--odd)}
svg{display:block;width:100%;height:2rem;margin-top:.25rem}
rect.up{fill:var(--up)}
rect.down{fill:var(--down)}
rect.odd{fill:var(--odd)}
rect.none{fill:var(--none);opacity:.35}
`

// StatusStyleHash is the hash of StatusStyle as a Content-Security-Policy source, and StatusCSP
// the whole policy of a status page.
var (
	StatusStyleHash = func() string {
		sum := sha256.Sum256([]byte(StatusStyle))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}()
	StatusCSP = "default-src 'none'; style-src " + StatusStyleHash + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)
