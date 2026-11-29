// One place for the repo and site URLs.
export const REPO = 'https://github.com/Docker-Hunterpedia/serverdock';
export const SITE = 'https://serverdock.oday-bakkour.com';

// Idle RAM of the whole stack in MB, S2 live watcher in CI (docs/research/05-phase0-measurements.md, 2026-11-28).
// Step 5 (Benchmarks) replaces this with the value read from benchmarks.json, whose source check guards it.
export const IDLE_RAM_MB = 54;
export const IDLE_CPU = '0.00%';
