import { rowA } from './lib/benchmarks';

// One place for the repo and site URLs.
export const REPO = 'https://github.com/Docker-Hunterpedia/serverdock';
export const SITE = 'https://serverdock.oday-bakkour.com';

// The headline figures come from benchmarks.json (Table A), whose source check (gate 11) guards them.
// Idle RAM of the whole stack in MB (S2 live watcher in CI) and idle CPU.
export const IDLE_RAM_MB = Math.round(Number.parseFloat(rowA('idle-ram').value));
export const IDLE_CPU = rowA('idle-cpu').value;
