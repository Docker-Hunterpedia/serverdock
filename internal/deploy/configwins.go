package deploy

// A setting saved in the panel that the live version's serverdock.toml decides will not apply
// at the next deploy: the answer to the save says so (plan 0044, A).

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
)

// savedSetting is one setting as saved. ceiling: the smaller of the panel's number and the
// file's is used, so only a number above the file's (0: none) is overridden.
type savedSetting struct {
	value   string
	ceiling bool
	number  int
}

// savedSettings are the settings a file can name, as the panel holds them, by the file's key.
// A time of a command around a deploy is under "<key>/timeout".
type savedSettings map[string]savedSetting

func (d *svcDeps) savedSettings(ctx context.Context, service int64) (savedSettings, error) {
	r, err := d.loadID(ctx, service)
	if err != nil {
		return nil, err
	}
	f, err := loadFrozen(ctx, d.DB.R, service)
	if err != nil {
		return nil, err
	}
	g, _, err := loadGit(ctx, d.DB.R, service)
	if err != nil {
		return nil, err
	}
	out := savedSettings{}
	text := func(key, v string) { out[key] = savedSetting{value: v} }
	upTo := func(key string, n int) { out[key] = savedSetting{value: strconv.Itoa(n), ceiling: true, number: n} }
	argv := func(key string, cmd []string) {
		b, _ := json.Marshal(cmd) // strings: never fails
		text(key, string(b))
	}
	text("app.port", strconv.FormatInt(r.containerPort.Int64, 10))
	text("health.path", r.healthKind+" "+r.healthPath.String)
	upTo("health.timeout", r.timeoutS)
	text("health.passes", strconv.Itoa(r.passes))
	text("app.strategy", r.strategy)
	text("app.drain", strconv.Itoa(r.drainS))
	text("app.stop_grace", strconv.Itoa(r.graceS))
	upTo("app.memory", f.memoryMB)
	upTo("app.cpus", f.cpusMilli)
	upTo("app.replicas", max(f.replicas, 1))
	argv("app.command", f.command)
	if f.static != nil {
		text("static.dir", f.static.Dir)
		text("static.spa", strconv.FormatBool(f.static.SPA))
	}
	for _, p := range f.processes {
		argv("processes."+p.Name+".command", p.Command)
		upTo("processes."+p.Name+".replicas", p.Replicas)
	}
	for key, c := range map[string]*DeployCommand{"deploy.before": f.before, "deploy.after": f.after} {
		if c == nil {
			c = &DeployCommand{}
		}
		argv(key, c.Command)
		upTo(key+"/timeout", c.TimeoutS)
	}
	text("build.dockerfile", g.dockerfile)
	return out, nil
}

// fileNumber is the number a file gives for a key whose smaller value is used.
func fileNumber(f appconfig.File, key string) int {
	of := func(n *int) int {
		if n == nil {
			return 0
		}
		return *n
	}
	task := func(c *appconfig.Command) int {
		if c == nil || c.TimeoutS == 0 {
			return DefaultCommandTimeoutS
		}
		return c.TimeoutS
	}
	switch key {
	case "health.timeout":
		return of(f.Health.TimeoutS)
	case "app.memory":
		return of(f.App.MemoryMB)
	case "app.cpus":
		return of(f.App.CPUsMilli)
	case "app.replicas":
		return of(f.App.Replicas)
	case "deploy.before/timeout":
		return task(f.Before)
	case "deploy.after/timeout":
		return task(f.After)
	}
	if name, ok := strings.CutPrefix(key, "processes."); ok {
		return of(f.Processes[strings.TrimSuffix(name, ".replicas")].Replicas)
	}
	return 0
}

// overridden are the keys of the changed settings that the file decides, and whether any
// other setting changed too.
func overridden(f appconfig.File, before, after savedSettings) (wins []string, others bool) {
	named := fileKeys(f)
	for key, now := range after {
		if was, ok := before[key]; ok && was.value == now.value {
			continue
		}
		base, _, _ := strings.Cut(key, "/")
		if slices.Contains(named, base) || base != key && slices.Contains(named, base+".command") {
			if !now.ceiling || now.number == 0 || now.number > fileNumber(f, key) {
				wins = append(wins, base)
				continue
			}
		}
		others = true
	}
	slices.Sort(wins)
	return slices.Compact(wins), others
}

// savedNotice is the answer to a save: usual, or that the file of the live version wins over
// what was just changed. before is what savedSettings gave before the save (nil: unknown).
func (d *svcDeps) savedNotice(ctx context.Context, service int64, before savedSettings, usual string) string {
	if s := savedText(ctx, d.DB.R, service, ""); s != "" {
		return s
	}
	r, err := d.loadID(ctx, service)
	if err != nil || before == nil || !r.activeSnap.Valid {
		return usual
	}
	live, err := ParseSnapshot(r.activeSnap.String)
	if err != nil || live.ConfigFileID == 0 {
		return usual
	}
	g, git, err := loadGit(ctx, d.DB.R, service)
	if err != nil || git && !g.configPath.Valid {
		return usual
	}
	file, err := readStored(ctx, d.DB.R, d.Box, service, live.ConfigFileID)
	if err != nil {
		return usual
	}
	after, err := d.savedSettings(ctx, service)
	if err != nil {
		return usual
	}
	wins, others := overridden(file, before, after)
	if len(wins) == 0 {
		return usual
	}
	where := "in the serverdock.toml you upload, and upload again"
	if git {
		where = "in " + configReadAt(g) + " in the repository and build again"
	}
	out := "Saved, but serverdock.toml sets " + agentNames(wins) + " and wins. Change it " + where + "."
	if others {
		out += " The other changes apply at the next deploy."
	}
	return out
}
