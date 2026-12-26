// The one door to xterm.js (plan 0047 A1): no other module imports the packages or their CSS, and this one is only
// reached through a dynamic `import()` of this file, so terminal, add-on and CSS stay in chunks of their own
// that load where a terminal is used (vite.config.ts keeps them out of the shared chunks; scripts/xterm-csp.test.mjs
// holds the rule). The build rewrites xterm.js for the panel's CSP (vite-xterm-csp.ts).
// The versions are pinned exactly. An update needs the comparison of what xterm.js answers to a program with the
// handlers in ../terminalproto.ts again (docs/security-risks.md).
import '@xterm/xterm/css/xterm.css';

export { FitAddon } from '@xterm/addon-fit';
export { Terminal } from '@xterm/xterm';
export type { ITerminalOptions, ITheme } from '@xterm/xterm';
