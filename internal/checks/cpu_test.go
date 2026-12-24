package checks

import (
	"strings"
	"testing"
)

// Lines of real /proc/cpuinfo files, cut to the flags that matter and some others.
const (
	haswell = "processor\t: 0\nmodel name\t: Intel Xeon E5-2680 v3\nflags\t\t: fpu sse4_2 movbe popcnt avx f16c fma abm bmi1 avx2 bmi2\n"
	sandy   = "processor\t: 0\nflags\t\t: fpu sse4_2 popcnt avx\n"
	qemu64  = "processor\t: 0\nflags\t\t: fpu sse2 lahf_lm\n"
	neoN1   = "processor\t: 0\nFeatures\t: fp asimd atomics fphp asimdhp cpuid asimdrdm lrcpc dcpop asimddp\n"
	pi4     = "processor\t: 0\nFeatures\t: fp asimd evtstrm crc32 cpuid\n"
)

func TestMissingCPUFeatures(t *testing.T) {
	for _, c := range []struct {
		engine, arch, info, missing string
		ok                          bool
	}{
		{"mongodb", "amd64", haswell, "", true},
		{"mongodb", "amd64", sandy, "", true},
		{"mongodb", "amd64", qemu64, "avx", true},
		{"mongodb", "arm64", neoN1, "", true},
		{"mongodb", "arm64", pi4, "atomics dcpop", true},
		{"clickhouse", "amd64", haswell, "", true},
		{"clickhouse", "amd64", sandy, "avx2 bmi1 bmi2 f16c fma abm movbe", true},
		{"clickhouse", "arm64", neoN1, "", true},
		{"clickhouse", "arm64", pi4, "atomics dcpop lrcpc", true},
		{"clickhouse", "amd64", "processor: 0\n", "", false},
		{"clickhouse", "riscv64", haswell, "", false},
		{"postgres", "amd64", "", "", true},
	} {
		got, ok := MissingCPUFeatures(c.engine, c.arch, []byte(c.info))
		if ok != c.ok || strings.Join(got, " ") != c.missing {
			t.Errorf("%s %s: %v %v", c.engine, c.arch, got, ok)
		}
	}
}

func TestMongoDBKernel(t *testing.T) {
	for release, want := range map[string]MongoKernel{
		"6.18.0\n": MongoKernelOK, "6.18.44-fc-v5705": MongoKernelOK, "6.19.0": MongoKernelBroken,
		"6.19.3-arch1-1": MongoKernelBroken, "7.0": MongoKernelBroken, "7.0.0": MongoKernelBroken,
		"7.0.5": MongoKernelBroken, "7.0.13": MongoKernelBroken, "7.0.14": MongoKernelOK,
		"7.0.0-28-generic": MongoKernelUnsure, "7.0.0-rc3": MongoKernelBroken, "7.0.5-1-generic": MongoKernelBroken,
		"7.1.0": MongoKernelOK, "5.15.0-101-generic": MongoKernelOK, "": MongoKernelOK, "x.y": MongoKernelOK,
	} {
		if got := MongoDBKernel(release); got != want {
			t.Errorf("%q: %d, want %d", release, got, want)
		}
	}
	if s := MongoDBKernelText("7.0.5-1-generic\n"); s != "MongoDB 8 does not start on Linux 7.0.5. Install 7.0.14 or later, or start the previous kernel." {
		t.Error(s)
	}
}
