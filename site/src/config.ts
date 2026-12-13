import { rowA } from './lib/benchmarks';

// One place for the repo and site URLs.
export const REPO = 'https://github.com/Docker-Hunterpedia/serverdock';
export const SITE = 'https://serverdock.oday-bakkour.com';

// The headline figures come from benchmarks.json (Table A), whose source check (gate 11) guards them.
// Idle RAM of the whole stack in MB (S2 live watcher in CI) and idle CPU.
export const IDLE_RAM_MB = Math.round(Number.parseFloat(rowA('idle-ram').value));
export const IDLE_CPU = rowA('idle-cpu').value;

// The one install command (plan 0024 D3). Every copy in the README, the docs and install.sh is
// compared with it by test/install-command.test.mjs, so no copy can point at another host.
export const INSTALL_URL = 'https://serverdock.oday-bakkour.com/install.sh';
// The short address forwards (302, site/public/_redirects) to the installer of the latest GitHub release.
// "Verify first" on the install page downloads from GitHub directly, for people who don't want the extra host.
export const INSTALL_DIRECT_URL = 'https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh';
export const INSTALL_CMD = `curl -fsSL --proto '=https' ${INSTALL_URL} | sudo sh`;
