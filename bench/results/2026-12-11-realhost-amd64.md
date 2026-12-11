# Bench results 2026-12-11 amd64

- Run type: **full run**
- Measurement path: `direct`
- Gates: **PASS**
- Binary: 59.7 MB raw, 21.9 MB gzip -9
- Gates use the median of per-run medians; tolerance +5% memory, +0.2 points CPU. 1 MB = 1,000,000 bytes.

## Scenario 2: single node: server + local agent + Caddy (S2 live watcher)

| run | samples | VmRSS median MB | VmRSS max MB | VmHWM max MB | RssAnon MB | RssFile MB | cgroup-inactive MB | idle CPU % |
|---|---|---|---|---|---|---|---|---|
| 1 | 31 | 60.1 | 63.3 | 63.3 | 14.0 | 46.1 | 14.9 | 0.01 |

Median of medians: VmRSS **60.1 MB**, idle CPU **0.01%**, VmHWM max 63.3 MB

| gate | value | limit | result |
|---|---|---|---|
| VmRSS median | 60.12 MB | 210.00 MB | pass |
| idle CPU | 0.01 % | 1.20 % | pass |
| VmRSS tripwire (warning) | 60.12 MB | 80.00 MB | pass |

## Scenario 4: remote node: agent + its own Caddy

| run | samples | VmRSS median MB | VmRSS max MB | VmHWM max MB | RssAnon MB | RssFile MB | cgroup-inactive MB | idle CPU % |
|---|---|---|---|---|---|---|---|---|
| 1 | 31 | 48.8 | 51.7 | 51.7 | 9.2 | 39.6 | 9.9 | 0.01 |

Median of medians: VmRSS **48.8 MB**, idle CPU **0.01%**, VmHWM max 51.7 MB

| gate | value | limit | result |
|---|---|---|---|
| VmRSS median | 48.77 MB | 105.00 MB | pass |
| idle CPU | 0.01 % | 0.70 % | pass |
| VmRSS tripwire (warning) | 48.77 MB | 50.00 MB | pass |

## Binary

| gate | value | limit | result |
|---|---|---|---|
| server binary gzip -9 | 21.87 MB | 40.00 MB | pass |

