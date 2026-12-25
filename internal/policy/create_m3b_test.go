package policy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const (
	tVolume = "sd-01234567-s7-data"
	tBind   = "/srv/bind/app"
	tPNet   = "serverdock-01234567-p3"
)

// m3bEnv is the Env array of a good M3b body.
func m3bEnv() []string {
	return []string{"DATABASE_URL=postgres://db/app", "LOG=info", "SD_DEPLOY_ID=12", "SD_ENV=production", "SD_FQDN=", "SD_COMMIT="}
}

// m3bTree is a good body with every M3b field: env, a volume and a bind mount,
// memory and CPU limits, no-new-privileges and the project endpoint.
func m3bTree(t testing.TB, withInstance bool) map[string]any {
	t.Helper()
	m := tree(t, withInstance)
	m["Env"] = anySlice(m3bEnv())
	hc := sub(m, "HostConfig")
	hc["Mounts"] = []any{
		map[string]any{"Type": "volume", "Source": tVolume, "Target": "/data"},
		map[string]any{"Type": "bind", "Source": tBind, "Target": "/srv/app", "ReadOnly": true,
			"BindOptions": map[string]any{"Propagation": "rprivate"}},
	}
	hc["Memory"] = 256 << 20
	hc["MemorySwap"] = 256 << 20
	hc["NanoCpus"] = 500_000_000
	hc["SecurityOpt"] = []any{"no-new-privileges:true"}
	sub(m, "NetworkingConfig", "EndpointsConfig")[tPNet] = map[string]any{"Aliases": []any{"web"}}
	return m
}

func anySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func m3bExact() *ExactCreate {
	return &ExactCreate{
		Env: m3bEnv(),
		Mounts: []MountExpect{
			{Type: "volume", Source: tVolume, Target: "/data"},
			{Type: "bind", Source: tBind, Target: "/srv/app", ReadOnly: true},
		},
		MemoryMB: 256, CPUsMilli: 500, NoNewPrivileges: true, ProjectNetwork: tPNet, Alias: "web",
	}
}

func mounts(m map[string]any) []any { return sub(m, "HostConfig")["Mounts"].([]any) }
func mount(m map[string]any, i int) map[string]any {
	return mounts(m)[i].(map[string]any)
}

// m3bRefusals is the fixture table for the M3b fields, applied to m3bTree.
var m3bRefusals = map[string]func(m map[string]any){
	// project endpoint
	"project endpoint number differs from the label": func(m map[string]any) {
		ec := sub(m, "NetworkingConfig", "EndpointsConfig")
		ec["serverdock-01234567-p4"] = ec[tPNet]
		delete(ec, tPNet)
	},
	"project endpoint of another install": func(m map[string]any) {
		ec := sub(m, "NetworkingConfig", "EndpointsConfig")
		ec["serverdock-89abcdef-p3"] = ec[tPNet]
		delete(ec, tPNet)
	},
	"project endpoint non-canonical number": func(m map[string]any) {
		ec := sub(m, "NetworkingConfig", "EndpointsConfig")
		ec["serverdock-01234567-p03"] = ec[tPNet]
		delete(ec, tPNet)
	},
	"project endpoint is the bridge": func(m map[string]any) {
		ec := sub(m, "NetworkingConfig", "EndpointsConfig")
		ec["bridge"] = ec[tPNet]
		delete(ec, tPNet)
	},
	"two aliases": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig", tPNet)["Aliases"] = []any{"web", "db"}
	},
	"no alias": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig", tPNet)["Aliases"] = []any{}
	},
	"alias is not a name": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig", tPNet)["Aliases"] = []any{"Web.example"}
	},
	"alias not a string": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig", tPNet)["Aliases"] = []any{7}
	},
	"project endpoint with an address": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig", tPNet)["IPAMConfig"] = map[string]any{"IPv4Address": "10.250.0.5"}
	},
	"project endpoint with links": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig", tPNet)["Links"] = []any{"x"}
	},
	"project endpoint not an object": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig")[tPNet] = "x"
	},
	"a third network": func(m map[string]any) {
		sub(m, "NetworkingConfig", "EndpointsConfig")["serverdock-01234567-p9"] = map[string]any{"Aliases": []any{"web"}}
	},

	// mounts: volumes
	"volume s<N> differs from the service label": func(m map[string]any) { mount(m, 0)["Source"] = "sd-01234567-s8-data" },
	"volume prefix lookalike s70":                func(m map[string]any) { mount(m, 0)["Source"] = "sd-01234567-s70-data" },
	"volume of another install":                  func(m map[string]any) { mount(m, 0)["Source"] = "sd-89abcdef-s7-data" },
	"volume name is not ours":                    func(m map[string]any) { mount(m, 0)["Source"] = "mydata" },
	"volume with an invalid short name":          func(m map[string]any) { mount(m, 0)["Source"] = "sd-01234567-s7-Data" },
	"volume with an empty short name":            func(m map[string]any) { mount(m, 0)["Source"] = "sd-01234567-s7-" },
	"volume with bind options": func(m map[string]any) {
		mount(m, 0)["BindOptions"] = map[string]any{"Propagation": "rprivate"}
	},
	"volume with VolumeOptions": func(m map[string]any) {
		mount(m, 0)["VolumeOptions"] = map[string]any{"NoCopy": true}
	},
	"same volume twice": func(m map[string]any) {
		mounts(m)[1] = map[string]any{"Type": "volume", "Source": tVolume, "Target": "/data2"}
	},

	// mounts: binds
	"bind propagation shared":  func(m map[string]any) { mount(m, 1)["BindOptions"] = map[string]any{"Propagation": "shared"} },
	"bind propagation rslave":  func(m map[string]any) { mount(m, 1)["BindOptions"] = map[string]any{"Propagation": "rslave"} },
	"bind propagation empty":   func(m map[string]any) { mount(m, 1)["BindOptions"] = map[string]any{"Propagation": ""} },
	"bind propagation missing": func(m map[string]any) { mount(m, 1)["BindOptions"] = map[string]any{} },
	"bind NonRecursive": func(m map[string]any) {
		mount(m, 1)["BindOptions"] = map[string]any{"Propagation": "rprivate", "NonRecursive": true}
	},
	"bind CreateMountpoint": func(m map[string]any) {
		mount(m, 1)["BindOptions"] = map[string]any{"Propagation": "rprivate", "CreateMountpoint": true}
	},
	"bind relative source": func(m map[string]any) { mount(m, 1)["Source"] = "srv/bind" },
	"bind source with ..":  func(m map[string]any) { mount(m, 1)["Source"] = "/srv/../etc" },
	"bind source with a comma": func(m map[string]any) {
		mount(m, 1)["Source"] = "/srv/a,b"
	},
	"bind source with a colon": func(m map[string]any) { mount(m, 1)["Source"] = "/srv/a:b" },
	"bind source not clean":    func(m map[string]any) { mount(m, 1)["Source"] = "/srv//bind" },
	"bind source with a control character": func(m map[string]any) {
		mount(m, 1)["Source"] = "/srv/a\u0007b"
	},
	"bind source empty": func(m map[string]any) { mount(m, 1)["Source"] = "" },

	// mounts: the rest
	"mount type tmpfs":   func(m map[string]any) { mount(m, 0)["Type"] = "tmpfs" },
	"mount type npipe":   func(m map[string]any) { mount(m, 0)["Type"] = "npipe" },
	"mount type image":   func(m map[string]any) { mount(m, 0)["Type"] = "image" },
	"mount type cluster": func(m map[string]any) { mount(m, 0)["Type"] = "cluster" },
	"mount type empty":   func(m map[string]any) { mount(m, 0)["Type"] = "" },
	"mount type missing": func(m map[string]any) { delete(mount(m, 0), "Type") },
	"TmpfsOptions":       func(m map[string]any) { mount(m, 0)["TmpfsOptions"] = map[string]any{"SizeBytes": 1} },
	"Consistency":        func(m map[string]any) { mount(m, 0)["Consistency"] = "cached" },
	"CreateMountpoint":   func(m map[string]any) { mount(m, 1)["CreateMountpoint"] = true },
	"mount ReadOnly string": func(m map[string]any) {
		mount(m, 0)["ReadOnly"] = "true"
	},
	"mount extra key":     func(m map[string]any) { mount(m, 0)["Labels"] = map[string]any{} },
	"mount case variant":  func(m map[string]any) { mount(m, 0)["target"] = "/x" },
	"mount not an object": func(m map[string]any) { mounts(m)[0] = "x" },
	"empty Mounts":        func(m map[string]any) { sub(m, "HostConfig")["Mounts"] = []any{} },
	"null Mounts":         func(m map[string]any) { sub(m, "HostConfig")["Mounts"] = nil },
	"Mounts not an array": func(m map[string]any) { sub(m, "HostConfig")["Mounts"] = map[string]any{} },
	"eleven mounts": func(m map[string]any) {
		var l []any
		for i := 0; i < 11; i++ {
			l = append(l, map[string]any{"Type": "volume", "Source": fmt.Sprintf("sd-01234567-s7-v%d", i), "Target": fmt.Sprintf("/v%d", i)})
		}
		sub(m, "HostConfig")["Mounts"] = l
	},
	"target /":            func(m map[string]any) { mount(m, 0)["Target"] = "/" },
	"target relative":     func(m map[string]any) { mount(m, 0)["Target"] = "data" },
	"target under /proc":  func(m map[string]any) { mount(m, 0)["Target"] = "/proc/x" },
	"target under /sys":   func(m map[string]any) { mount(m, 0)["Target"] = "/sys" },
	"target under /dev":   func(m map[string]any) { mount(m, 0)["Target"] = "/dev/shm" },
	"target not clean":    func(m map[string]any) { mount(m, 0)["Target"] = "/data/" },
	"target with a space": func(m map[string]any) { mount(m, 0)["Target"] = "/my data" },
	"target with a colon": func(m map[string]any) { mount(m, 0)["Target"] = "/a:b" },
	"target not ASCII":    func(m map[string]any) { mount(m, 0)["Target"] = "/dät" },
	"target too long":     func(m map[string]any) { mount(m, 0)["Target"] = "/" + strings.Repeat("a", 255) },
	"two mounts one target": func(m map[string]any) {
		mount(m, 1)["Target"] = "/data"
	},

	// limits
	"Memory without swap": func(m map[string]any) { delete(sub(m, "HostConfig"), "MemorySwap") },
	"swap without memory": func(m map[string]any) { delete(sub(m, "HostConfig"), "Memory") },
	"swap differs":        func(m map[string]any) { sub(m, "HostConfig")["MemorySwap"] = 512 << 20 },
	"swap -1 (unlimited)": func(m map[string]any) { sub(m, "HostConfig")["MemorySwap"] = -1 },
	"memory below 32 MiB": func(m map[string]any) {
		sub(m, "HostConfig")["Memory"] = 31 << 20
		sub(m, "HostConfig")["MemorySwap"] = 31 << 20
	},
	"memory 0":        func(m map[string]any) { sub(m, "HostConfig")["Memory"] = 0; sub(m, "HostConfig")["MemorySwap"] = 0 },
	"memory negative": func(m map[string]any) { sub(m, "HostConfig")["Memory"] = -1; sub(m, "HostConfig")["MemorySwap"] = -1 },
	"memory a fraction": func(m map[string]any) {
		sub(m, "HostConfig")["Memory"] = 268435456.5
		sub(m, "HostConfig")["MemorySwap"] = 268435456.5
	},
	"memory a string": func(m map[string]any) { sub(m, "HostConfig")["Memory"] = "256m" },
	"memory absurd": func(m map[string]any) {
		sub(m, "HostConfig")["Memory"] = int64(1) << 60
		sub(m, "HostConfig")["MemorySwap"] = int64(1) << 60
	},
	"NanoCpus below 0.05":  func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = 10_000_000 },
	"NanoCpus not a step":  func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = 75_000_000 },
	"NanoCpus 0":           func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = 0 },
	"NanoCpus negative":    func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = -50_000_000 },
	"NanoCpus a string":    func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = "1" },
	"NanoCpus huge":        func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = int64(1) << 60 },
	"SecurityOpt seccomp":  func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = []any{"seccomp=unconfined"} },
	"SecurityOpt apparmor": func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = []any{"apparmor=unconfined"} },
	"SecurityOpt false":    func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = []any{"no-new-privileges:false"} },
	"SecurityOpt bare":     func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = []any{"no-new-privileges"} },
	"SecurityOpt two": func(m map[string]any) {
		sub(m, "HostConfig")["SecurityOpt"] = []any{"no-new-privileges:true", "label=disable"}
	},
	"SecurityOpt empty":    func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = []any{} },
	"SecurityOpt a string": func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = "no-new-privileges:true" },

	// the fields that stay refused
	"Tmpfs":               func(m map[string]any) { sub(m, "HostConfig")["Tmpfs"] = map[string]any{"/x": ""} },
	"OomKillDisable":      func(m map[string]any) { sub(m, "HostConfig")["OomKillDisable"] = true },
	"OomScoreAdj":         func(m map[string]any) { sub(m, "HostConfig")["OomScoreAdj"] = -1000 },
	"CpuShares":           func(m map[string]any) { sub(m, "HostConfig")["CpuShares"] = 2 },
	"CpusetCpus":          func(m map[string]any) { sub(m, "HostConfig")["CpusetCpus"] = "0" },
	"MemoryReservation":   func(m map[string]any) { sub(m, "HostConfig")["MemoryReservation"] = 1 << 20 },
	"KernelMemory":        func(m map[string]any) { sub(m, "HostConfig")["KernelMemory"] = 1 << 20 },
	"StorageOpt":          func(m map[string]any) { sub(m, "HostConfig")["StorageOpt"] = map[string]any{"size": "1g"} },
	"CpuQuota":            func(m map[string]any) { sub(m, "HostConfig")["CpuQuota"] = 1000 },
	"BlkioWeight":         func(m map[string]any) { sub(m, "HostConfig")["BlkioWeight"] = 10 },
	"Ulimits":             func(m map[string]any) { sub(m, "HostConfig")["Ulimits"] = []any{} },
	"ReadonlyRootfs":      func(m map[string]any) { sub(m, "HostConfig")["ReadonlyRootfs"] = true },
	"case-variant Memory": func(m map[string]any) { sub(m, "HostConfig")["memory"] = 1 },
	"case-variant Mounts": func(m map[string]any) { sub(m, "HostConfig")["MOUNTS"] = []any{} },

	// env
	"Env null":                 func(m map[string]any) { m["Env"] = nil },
	"Env empty":                func(m map[string]any) { m["Env"] = []any{} },
	"Env a string":             func(m map[string]any) { m["Env"] = "A=1" },
	"Env entry not a string":   func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), 5) },
	"Env without context vars": func(m map[string]any) { m["Env"] = []any{"A=1"} },
	"Env missing SD_COMMIT": func(m map[string]any) {
		m["Env"] = anySlice(m3bEnv()[:5])
	},
	"Env entry without =":        func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "NOEQUALS") },
	"Env empty name":             func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "=x") },
	"Env invalid name":           func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A-B=x") },
	"Env name starts with digit": func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "1A=x") },
	"Env name too long":          func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), strings.Repeat("A", 129)+"=x") },
	"Env duplicate":              func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "LOG=debug") },
	"Env duplicate context":      func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "SD_ENV=production") },
	"Env reserved SD_X":          func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "SD_X=1") },
	"Env reserved sd_ lowercase": func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "sd_x=1") },
	"Env reserved Sd_":           func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "Sd_deploy_id=1") },
	"Env SD_ENV not an environment name": func(m map[string]any) { // plan 0039: an environment's name is allowed
		e := m3bEnv()
		e[3] = "SD_ENV=Staging"
		m["Env"] = anySlice(e)
	},
	"Env SD_DEPLOY_ID not the deploy": func(m map[string]any) {
		e := m3bEnv()
		e[2] = "SD_DEPLOY_ID=13"
		m["Env"] = anySlice(e)
	},
	"Env NUL in a value":    func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A=x\x00y") },
	"Env control character": func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A=x\x1by") },
	"Env bell":              func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A=\a") },
	"Env 101 variables": func(m map[string]any) {
		e := anySlice(m3bEnv())
		for i := 0; i < 99; i++ { // 2 user + 99 = 101
			e = append(e, fmt.Sprintf("V%d=1", i))
		}
		m["Env"] = e
	},
	"Env over the cap": func(m map[string]any) {
		e := anySlice(m3bEnv())
		for i := 0; i < 3; i++ {
			e = append(e, fmt.Sprintf("BIG%d=%s", i, strings.Repeat("a", 9<<10)))
		}
		m["Env"] = e
	},
	"Env over the cap through escaping": func(m map[string]any) {
		// 5000 "<" are 5000 bytes raw and 30000 encoded (< is 6 bytes).
		m["Env"] = append(anySlice(m3bEnv()), "A="+strings.Repeat("<", 5000))
	},
}

func TestM3bBodyIsAcceptedByBothChecks(t *testing.T) {
	exp := goodExp()
	if err := CheckCreateAgent(enc(m3bTree(t, true)), exp); err != nil {
		t.Fatalf("agent: %v", err)
	}
	exp.Exact = m3bExact()
	if err := CheckCreateControlPlane(enc(m3bTree(t, false)), exp); err != nil {
		t.Fatalf("control plane: %v", err)
	}
	// The agent's real expectations: no label values, no Exact.
	a := goodExp()
	a.Project, a.Service, a.Deploy, a.Attempt, a.ContainerPort = "", "", "", "", 0
	if err := CheckCreateAgent(enc(m3bTree(t, true)), a); err != nil {
		t.Fatalf("agent without label values: %v", err)
	}
}

func TestM3bFixturesAreRefusedByBothChecks(t *testing.T) {
	exp := goodExp()
	a := goodExp()
	a.Project, a.Service, a.Deploy, a.Attempt, a.ContainerPort = "", "", "", "", 0
	cp := goodExp()
	cp.Exact = m3bExact()
	for name, mod := range m3bRefusals {
		m := m3bTree(t, true)
		mod(m)
		if err := CheckCreateAgent(enc(m), exp); err == nil {
			t.Errorf("agent (full expectations) accepted %q: %s", name, enc(m))
		}
		if err := CheckCreateAgent(enc(m), a); err == nil {
			t.Errorf("agent (real expectations) accepted %q: %s", name, enc(m))
		}
		m5 := m3bTree(t, false)
		mod(m5)
		if err := CheckCreateControlPlane(enc(m5), cp); err == nil {
			t.Errorf("control plane accepted %q: %s", name, enc(m5))
		}
	}
}

// The control plane knows exactly what it built; any other valid body is refused.
func TestControlPlaneRequiresExactlyWhatItBuilt(t *testing.T) {
	for name, mod := range map[string]func(m map[string]any){
		"env order": func(m map[string]any) {
			e := m3bEnv()
			e[0], e[1] = e[1], e[0]
			m["Env"] = anySlice(e)
		},
		"another user variable": func(m map[string]any) {
			e := m3bEnv()
			e[1] = "LOG=debug"
			m["Env"] = anySlice(e)
		},
		"env absent":          func(m map[string]any) { delete(m, "Env") },
		"mounts absent":       func(m map[string]any) { delete(sub(m, "HostConfig"), "Mounts") },
		"a mount fewer":       func(m map[string]any) { sub(m, "HostConfig")["Mounts"] = mounts(m)[:1] },
		"mount order":         func(m map[string]any) { l := mounts(m); l[0], l[1] = l[1], l[0] },
		"a mount read-write":  func(m map[string]any) { mount(m, 1)["ReadOnly"] = false },
		"a mount read-only":   func(m map[string]any) { mount(m, 0)["ReadOnly"] = true },
		"another target":      func(m map[string]any) { mount(m, 0)["Target"] = "/other" },
		"another bind source": func(m map[string]any) { mount(m, 1)["Source"] = "/srv/bind/other" },
		"another volume":      func(m map[string]any) { mount(m, 0)["Source"] = "sd-01234567-s7-other" },
		"limits absent": func(m map[string]any) {
			delete(sub(m, "HostConfig"), "Memory")
			delete(sub(m, "HostConfig"), "MemorySwap")
		},
		"cpu absent":               func(m map[string]any) { delete(sub(m, "HostConfig"), "NanoCpus") },
		"no-new-privileges absent": func(m map[string]any) { delete(sub(m, "HostConfig"), "SecurityOpt") },
		"another memory limit": func(m map[string]any) {
			sub(m, "HostConfig")["Memory"] = 512 << 20
			sub(m, "HostConfig")["MemorySwap"] = 512 << 20
		},
		"another cpu limit":       func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = 1_000_000_000 },
		"project endpoint absent": func(m map[string]any) { delete(sub(m, "NetworkingConfig", "EndpointsConfig"), tPNet) },
		"another alias": func(m map[string]any) {
			sub(m, "NetworkingConfig", "EndpointsConfig", tPNet)["Aliases"] = []any{"api"}
		},
	} {
		exp := goodExp()
		exp.Exact = m3bExact()
		m := m3bTree(t, false)
		mod(m)
		if err := CheckCreateControlPlane(enc(m), exp); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// And the other way: an M3a expectation refuses an M3b body.
	exp := goodExp()
	exp.Exact = &ExactCreate{}
	for name, mod := range map[string]func(m map[string]any){
		"env":    func(m map[string]any) { m["Env"] = anySlice(m3bEnv()) },
		"mounts": func(m map[string]any) { sub(m, "HostConfig")["Mounts"] = mounts(m3bTree(t, false)) },
		"memory": func(m map[string]any) {
			sub(m, "HostConfig")["Memory"] = 256 << 20
			sub(m, "HostConfig")["MemorySwap"] = 256 << 20
		},
		"cpus":   func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = 500_000_000 },
		"secopt": func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = []any{"no-new-privileges:true"} },
		"project": func(m map[string]any) {
			sub(m, "NetworkingConfig", "EndpointsConfig")[tPNet] = map[string]any{"Aliases": []any{"web"}}
		},
	} {
		m := tree(t, false)
		mod(m)
		if err := CheckCreateControlPlane(enc(m), exp); err == nil {
			t.Errorf("an M3a expectation accepted a body with %s", name)
		}
	}
}

func TestM3bOptionalFieldsAreOptionalForTheAgent(t *testing.T) {
	exp := goodExp()
	for name, mod := range map[string]func(m map[string]any){
		"no env":    func(m map[string]any) { delete(m, "Env") },
		"no mounts": func(m map[string]any) { delete(sub(m, "HostConfig"), "Mounts") },
		"no limits": func(m map[string]any) {
			delete(sub(m, "HostConfig"), "Memory")
			delete(sub(m, "HostConfig"), "MemorySwap")
			delete(sub(m, "HostConfig"), "NanoCpus")
		},
		"no secopt":   func(m map[string]any) { delete(sub(m, "HostConfig"), "SecurityOpt") },
		"no project":  func(m map[string]any) { delete(sub(m, "NetworkingConfig", "EndpointsConfig"), tPNet) },
		"bind w/o bo": func(m map[string]any) { delete(mount(m, 1), "BindOptions") },
		"ten mounts": func(m map[string]any) {
			var l []any
			for i := 0; i < 10; i++ {
				l = append(l, map[string]any{"Type": "volume", "Source": fmt.Sprintf("sd-01234567-s7-v%d", i), "Target": fmt.Sprintf("/v%d", i)})
			}
			sub(m, "HostConfig")["Mounts"] = l
		},
		"memory at the floor": func(m map[string]any) {
			sub(m, "HostConfig")["Memory"] = 32 << 20
			sub(m, "HostConfig")["MemorySwap"] = 32 << 20
		},
		"cpu at the floor": func(m map[string]any) { sub(m, "HostConfig")["NanoCpus"] = 50_000_000 },
		"100 user variables": func(m map[string]any) {
			e := anySlice(m3bEnv()[2:])
			for i := 0; i < 100; i++ {
				e = append(e, fmt.Sprintf("V%d=1", i))
			}
			m["Env"] = e
		},
		"tab and newlines in a value": func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A=a\tb\nc\r\nd") },
		"unicode value":               func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A=héllo wörld ✓") },
		"empty value":                 func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "EMPTY=") },
		"value with =":                func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A=b=c") },
		"name with 128 characters":    func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), strings.Repeat("A", 128)+"=x") },
		"lowercase name":              func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "path=x") },
	} {
		m := m3bTree(t, true)
		mod(m)
		if err := CheckCreateAgent(enc(m), exp); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestM3bErrorsNeverEchoEnvValuesOrMountSources(t *testing.T) {
	const secret = "s3cr3t-value-xyz"
	for name, mod := range map[string]func(m map[string]any){
		"bad name":   func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A-B="+secret) },
		"nul":        func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A="+secret+"\x00") },
		"no equals":  func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), secret) },
		"reserved":   func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "SD_X="+secret) },
		"dup":        func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "LOG="+secret) },
		"over cap":   func(m map[string]any) { m["Env"] = append(anySlice(m3bEnv()), "A="+secret+strings.Repeat("a", 25<<10)) },
		"SD_ENV":     func(m map[string]any) { e := m3bEnv(); e[3] = "SD_ENV=!" + secret; m["Env"] = anySlice(e) },
		"deploy id":  func(m map[string]any) { e := m3bEnv(); e[2] = "SD_DEPLOY_ID=" + secret; m["Env"] = anySlice(e) },
		"mount src":  func(m map[string]any) { mount(m, 0)["Source"] = secret },
		"mount type": func(m map[string]any) { mount(m, 0)["Type"] = secret },
		"mount tgt":  func(m map[string]any) { mount(m, 0)["Target"] = "/" + secret + " x" },
		"secopt":     func(m map[string]any) { sub(m, "HostConfig")["SecurityOpt"] = []any{secret} },
		"endpoint":   func(m map[string]any) { sub(m, "NetworkingConfig", "EndpointsConfig")[secret] = map[string]any{} },
	} {
		m := m3bTree(t, true)
		mod(m)
		err := CheckCreateAgent(enc(m), goodExp())
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error echoes a value: %v", name, err)
		}
	}
}

func TestM3bHostLimitChecks(t *testing.T) {
	if err := ValidateMemoryAgainstHost(512, 1<<30); err != nil {
		t.Error(err)
	}
	for _, mb := range []int{31, 2048} {
		if ValidateMemoryAgainstHost(mb, 1<<30) == nil {
			t.Errorf("memory %d MB accepted on a 1 GiB host", mb)
		}
	}
	if ValidateMemoryAgainstHost(64, 0) == nil {
		t.Error("memory accepted with no host total")
	}
	if err := ValidateCPUsAgainstHost(2000, 2); err != nil {
		t.Error(err)
	}
	for _, c := range []int{40, 75, 2050} {
		if ValidateCPUsAgainstHost(c, 2) == nil {
			t.Errorf("cpus %d accepted on 2 CPUs", c)
		}
	}
	if ValidateCPUsAgainstHost(50, 0) == nil {
		t.Error("cpus accepted with no host count")
	}
}

func TestControlPlaneNeedsTheInstanceForVolumesAndTheProjectEndpoint(t *testing.T) {
	exp := goodExp()
	exp.Instance = ""
	exp.Exact = m3bExact()
	if err := CheckCreateControlPlane(enc(m3bTree(t, false)), exp); err == nil {
		t.Error("accepted volumes and a project endpoint with no install id")
	}
	exp.Instance = "xyz"
	if err := CheckCreateControlPlane(enc(m3bTree(t, false)), exp); err == nil {
		t.Error("accepted a malformed install id")
	}
}

// fuzzShape is the schema of every body the agent check may accept. A body that
// passes the check must decode into it with unknown fields refused, and must
// re-encode to the same canonical JSON: so no key was dropped, duplicated or
// matched case-insensitively behind the checker's back. Optional fields are
// pointers so that presence is kept.
type fuzzShape struct {
	Image        string              `json:"Image"`
	Labels       map[string]string   `json:"Labels"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	Env          *[]string           `json:"Env,omitempty"`
	Cmd          *[]string           `json:"Cmd,omitempty"`
	Entrypoint   *[]string           `json:"Entrypoint,omitempty"`
	User         *string             `json:"User,omitempty"`
	WorkingDir   *string             `json:"WorkingDir,omitempty"`
	Healthcheck  *struct {
		Test        []string `json:"Test"`
		Interval    int64    `json:"Interval"`
		Timeout     int64    `json:"Timeout"`
		Retries     int      `json:"Retries"`
		StartPeriod *int64   `json:"StartPeriod,omitempty"`
	} `json:"Healthcheck,omitempty"`
	HostConfig struct {
		RestartPolicy struct {
			Name              string `json:"Name"`
			MaximumRetryCount *int   `json:"MaximumRetryCount,omitempty"`
		} `json:"RestartPolicy"`
		LogConfig struct {
			Type   string            `json:"Type"`
			Config map[string]string `json:"Config"`
		} `json:"LogConfig"`
		NetworkMode string `json:"NetworkMode"`
		PidsLimit   int64  `json:"PidsLimit"`
		Mounts      *[]struct {
			Type        string `json:"Type"`
			Source      string `json:"Source"`
			Target      string `json:"Target"`
			ReadOnly    *bool  `json:"ReadOnly,omitempty"`
			BindOptions *struct {
				Propagation string `json:"Propagation"`
			} `json:"BindOptions,omitempty"`
		} `json:"Mounts,omitempty"`
		Memory      *int64    `json:"Memory,omitempty"`
		MemorySwap  *int64    `json:"MemorySwap,omitempty"`
		NanoCpus    *int64    `json:"NanoCpus,omitempty"`
		SecurityOpt *[]string `json:"SecurityOpt,omitempty"`
		Init        *bool     `json:"Init,omitempty"`
		ShmSize     *int64    `json:"ShmSize,omitempty"`
	} `json:"HostConfig"`
	NetworkingConfig struct {
		EndpointsConfig map[string]struct {
			IPAMConfig *struct {
				IPv4Address string `json:"IPv4Address"`
			} `json:"IPAMConfig,omitempty"`
			Aliases *[]string `json:"Aliases,omitempty"`
		} `json:"EndpointsConfig"`
	} `json:"NetworkingConfig"`
}

func canonJSON(b []byte) string {
	var m any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if d.Decode(&m) != nil {
		return ""
	}
	out, _ := json.Marshal(m)
	return string(out)
}

// acceptedShapeOK is the fuzz property: an accepted body is exactly its own
// decoding into fuzzShape.
func acceptedShapeOK(b []byte) error {
	var s fuzzShape
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return fmt.Errorf("does not fit the schema: %w", err)
	}
	re, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if canonJSON(re) != canonJSON(b) {
		return fmt.Errorf("re-encodes differently: %s", re)
	}
	return nil
}

// json.Marshal turns invalid UTF-8 into U+FFFD, so this one is written as bytes.
func TestEnvValueWithInvalidUTF8IsRefused(t *testing.T) {
	good := string(enc(m3bTree(t, true)))
	bad := strings.Replace(good, `"SD_FQDN="`, "\"SD_FQDN=\xff\xfe\"", 1)
	if bad == good {
		t.Fatal("fixture not applied")
	}
	if err := CheckCreateAgent([]byte(bad), goodExp()); err == nil {
		t.Error("accepted an env value that is not UTF-8")
	}
}

// The agent accepts any environment's name in SD_ENV (plan 0039); the control plane still wants
// exactly the one it built.
func TestSDEnvOfAnotherEnvironment(t *testing.T) {
	tree := m3bTree(t, true)
	e := m3bEnv()
	e[3] = "SD_ENV=staging"
	tree["Env"] = anySlice(e)
	agent := goodExp()
	agent.Exact = nil
	if err := CheckCreateAgent(enc(tree), agent); err != nil {
		t.Errorf("agent: %v", err)
	}
	if err := CheckCreateControlPlane(enc(tree), goodExp()); err == nil {
		t.Error("the control plane accepted another environment than it built")
	}
}
