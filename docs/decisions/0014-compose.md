# 0014 — Compose stacks: our own allowlist reader, our policy, our orchestrator

**Status:** proposed 2026-12-10 (plan 0008, M6). Needs `security` and `footprint` review.

**Context.** Plan 0002 asks for Compose deploys that are policy-checked: Compose files are untrusted, interpolation must never read the process environment, there is no remote `include`/`extends`, file references stay inside the project directory, the policy runs on the fully resolved model, and a long deny list applies (privileged, host namespaces, `cgroup_parent`, `security_opt` with `unconfined`, `sysctls`, devices, host-IP port bindings, external networks and volumes, `serverdock.*` labels). It proposed compose-go v2 and asked the ADR to report its init cost and binary delta.

**Measurements.** `go.yaml.in/yaml/v3` is already linked into the release binary (Caddy uses it: 286 symbols in `serverdock` at `8321899`), so a reader on top of it adds only our own code and no `init()` work. compose-go v2 would add, besides its own loader, `github.com/go-viper/mapstructure/v2`, `github.com/docker/go-units`, `github.com/joho/godotenv`, `github.com/mattn/go-shellwords`, `github.com/xhit/go-str2duration`, `github.com/distribution/reference` and `github.com/opencontainers/go-digest` (compose-go v2.x `go.mod`), most of which would be new to the binary. We did not add it to measure it, because the reader below meets every rule without it; the measured cost of our package is in plan 0008 step 9.

**Decision.**

1. **Our own reader (`internal/compose`) on yaml v3 nodes.** It reads only the keys ServerDock can honour and refuses everything else, listing every refused key with a reason. Nothing is silently ignored.
2. **Interpolation** (`$VAR`, `${VAR}`, `${VAR:-x}`, `${VAR-x}`, `${VAR:?msg}`, `${VAR?msg}`, `$$`) reads only the variables sent with the request. It runs on scalar values after parsing (keys are never interpolated), before the policy.
3. **Policy on the resolved model.** The reader produces a typed model (short and long syntax merged, interpolation done); the policy judges that model, so `privileged: ${X}` is refused for what it resolves to, not for its text.
4. **One ServerDock service per Compose service, in one project** (the stack name). The deploy is done by calling the existing actions as the same actor (`services.create`, `services.update`, `services.set_command`, `services.env_set`, `services.set_volumes`, `services.set_resources`, `services.deploy`), in `depends_on` order. The M3a deploy engine, the M3b volume, network and limit rules, risk tiers and audit apply unchanged; each change has its own audit row.
5. **Sources.** Phase 1 takes an inline or uploaded file, which may reference no file at all. `compose.Source` is the hook for git: a directory source resolves `env_file`, `include`, `extends.file`, `build.context`, `configs.*.file` and `secrets.*.file` with `compose.InsideDir` (no absolute path, no `..`, symlinks resolved before the check). URLs are refused for every source.

**Consequences.**
- No new dependency; a Compose feature arrives only when someone writes its reader rule and its policy test.
- Stacks that use unsupported features are refused with a list, which is honest but means some real-world files need edits. The Phase 2 "Compose conformance test suite" item measures how many.
- `services.set_command` (argv only, with `$(NAME)` references to the service's own variables) is added to the service model so that Compose `command` can be honoured without a shell.

What a second apply takes from the file and what stays from the app is [ADR 0041](0041-compose-what-wins.md) (plan 0044).
