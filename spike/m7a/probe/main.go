//go:build m7aspike && linux

// Command probe is the plan 0009 step 1 spike's per-line effect check (V1 to V3, V5, V8).
// It tries, from inside the unit's sandbox, one thing per hardening line and prints what the
// kernel answered. Run it twice, as the same user with no sandbox (the baseline) and under
// the unit, and diff the two. Standard library only; it is throwaway tooling.
package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func errno(err error) string {
	if err == nil {
		return "ok"
	}
	if e, ok := err.(*os.PathError); ok {
		err = e.Err
	}
	if e, ok := err.(*exec.Error); ok {
		err = e.Err
	}
	if e, ok := err.(*os.SyscallError); ok {
		err = e.Err
	}
	return err.Error()
}

func row(line, what, got string) { fmt.Printf("%-26s %-44s %s\n", line, what, got) }

func writeFile(p string) string {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		f.Close()
		os.Remove(p)
	}
	return errno(err)
}

func statusLine(key string) string {
	b, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, key+":") {
			return strings.TrimSpace(strings.TrimPrefix(l, key+":"))
		}
	}
	return "?"
}

func main() {
	row("User", "uid/gid/groups", fmt.Sprint(os.Getuid(), os.Getgid(), groups()))
	for _, k := range []string{"NoNewPrivs", "Seccomp", "CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		row("Process status", k, statusLine(k))
	}

	// V1: Docker socket under ProtectSystem=strict, PrivateDevices, SupplementaryGroups.
	conn, err := net.DialTimeout("unix", "/var/run/docker.sock", 3*time.Second)
	if err == nil {
		_, _ = conn.Write([]byte("GET /_ping HTTP/1.0\r\n\r\n"))
		buf := make([]byte, 64)
		n, _ := conn.Read(buf)
		conn.Close()
		row("SupplementaryGroups", "GET /_ping on /var/run/docker.sock", strings.SplitN(string(buf[:n]), "\r\n", 2)[0])
	} else {
		row("SupplementaryGroups", "connect /var/run/docker.sock", errno(err))
	}

	// V2: low ports with the ambient capability.
	for _, a := range []string{":80", ":443", "127.0.0.1:81"} {
		l, err := net.Listen("tcp", a)
		if err == nil {
			l.Close()
		}
		row("AmbientCapabilities", "listen "+a, errno(err))
	}

	// V3 and friends.
	_, err = exec.Command("/bin/true").Output()
	row("NoExecPaths=/", "exec /bin/true", errno(err))
	_, err = exec.Command("/var/lib/serverdock/bin/serverdock", "version").Output()
	row("ExecPaths=bin/", "exec DATA/bin/serverdock version", errno(err))
	b, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err == nil {
		_ = syscall.Munmap(b)
	}
	row("MemoryDenyWriteExecute", "mmap anonymous RWX", errno(err))
	b, err = syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err == nil {
		_, _, e := syscall.Syscall(syscall.SYS_MPROTECT, uintptr(unsafe.Pointer(&b[0])), 4096, syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC)
		if e != 0 {
			err = e
		}
		_ = syscall.Munmap(b)
	}
	row("MemoryDenyWriteExecute", "mprotect RW -> RWX", errno(err))
	for _, n := range []struct {
		name string
		flag int
	}{{"CLONE_NEWUSER", syscall.CLONE_NEWUSER}, {"CLONE_NEWNS", syscall.CLONE_NEWNS}, {"CLONE_NEWNET", syscall.CLONE_NEWNET}} {
		// unshare from a locked OS thread so the main thread is not changed.
		ch := make(chan string)
		go func() {
			lockThread()
			ch <- errno(syscall.Unshare(n.flag))
		}()
		row("RestrictNamespaces", "unshare "+n.name, <-ch)
	}
	for _, fam := range []struct {
		name string
		af   int
	}{{"AF_UNIX", syscall.AF_UNIX}, {"AF_INET", syscall.AF_INET}, {"AF_INET6", syscall.AF_INET6}, {"AF_NETLINK", syscall.AF_NETLINK}, {"AF_PACKET", syscall.AF_PACKET}, {"AF_VSOCK", 40}, {"AF_BLUETOOTH", 31}} {
		typ := syscall.SOCK_DGRAM
		proto := 0
		if fam.af == syscall.AF_NETLINK {
			typ, proto = syscall.SOCK_RAW, syscall.NETLINK_ROUTE
		}
		if fam.af == syscall.AF_PACKET {
			typ = syscall.SOCK_RAW
		}
		fd, err := syscall.Socket(fam.af, typ, proto)
		if err == nil {
			syscall.Close(fd)
		}
		row("RestrictAddressFamilies", "socket "+fam.name, errno(err))
	}
	// SystemCallFilter: calls outside @system-service that need no capability to succeed.
	// perf_event_open(NULL, ...) answers EFAULT when it is allowed and EPERM when filtered;
	// process_vm_readv with no vectors answers 0 when allowed.
	_, _, e := syscall.Syscall6(298, 0, 0, ^uintptr(0), ^uintptr(0), 0, 0) // SYS_PERF_EVENT_OPEN on amd64
	row("SystemCallFilter", "perf_event_open (@debug, not in @system-service)", errnoOf(e)+" (allowed shows as bad address)")
	_, _, e = syscall.Syscall6(310, uintptr(os.Getpid()), 0, 0, 0, 0, 0) // SYS_PROCESS_VM_READV
	row("SystemCallFilter", "process_vm_readv (@debug)", errnoOf(e))
	_, _, e = syscall.Syscall(135, 0xffffffff, 0, 0) // personality(query)
	row("SystemCallFilter", "personality(query) (@default)", errnoOf(e))
	_, _, e = syscall.Syscall(135, 0x0008, 0, 0) // PER_LINUX32 set
	row("LockPersonality", "personality(PER_LINUX32)", errnoOf(e))
	_, _, e = syscall.Syscall(syscall.SYS_ADJTIMEX, uintptr(unsafe.Pointer(&make([]byte, 208)[0])), 0, 0)
	row("ProtectClock", "adjtimex(modes=0) read", errnoOf(e))
	var sp [8]byte // struct sched_param is one int; SCHED_FIFO = 1
	_, _, e = syscall.Syscall(syscall.SYS_SCHED_SETSCHEDULER, 0, 1, uintptr(unsafe.Pointer(&sp[0])))
	row("RestrictRealtime", "sched_setscheduler(SCHED_FIFO)", errnoOf(e))
	_, _, e = syscall.Syscall(syscall.SYS_SETHOSTNAME, uintptr(unsafe.Pointer(&[]byte("x\x00")[0])), 1, 0)
	row("ProtectHostname", "sethostname", errnoOf(e))
	p := "/var/lib/serverdock/.probe-suid"
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err == nil {
		f.Close()
		row("RestrictSUIDSGID", "chmod 04755 on own file in DATA", errno(syscall.Chmod(p, 0o4755)))
		os.Remove(p)
	} else {
		row("RestrictSUIDSGID", "create file in DATA", errno(err))
	}

	// File system views.
	row("ProtectSystem=strict", "create /etc/sd-probe", writeFile("/etc/sd-probe"))
	row("ProtectSystem=strict", "create /usr/sd-probe", writeFile("/usr/sd-probe"))
	row("ProtectSystem=strict", "create /var/lib/sd-probe", writeFile("/var/lib/sd-probe"))
	row("ProtectSystem=strict", "create /var/lib/serverdock-cli/x", writeFile("/var/lib/serverdock-cli/x"))
	row("ReadWritePaths=DATA", "create DATA/.sd-probe", writeFile("/var/lib/serverdock/.sd-probe"))
	row("ProtectHome=read-only", "create /home/sd-probe", writeFile("/home/sd-probe"))
	row("PrivateTmp", "create /tmp/sd-probe", writeFile("/tmp/sd-probe"))
	_, err = os.Stat("/tmp/sd-host-marker")
	row("PrivateTmp", "see /tmp/sd-host-marker made by the host", errno(err))
	_, err = os.Stat("/dev/shm/sd-host-marker")
	row("PrivateIPC", "see /dev/shm/sd-host-marker", errno(err))
	for _, d := range []string{"/dev/mem", "/dev/kmsg", "/dev/sda", "/dev/null", "/dev/urandom"} {
		_, err = os.Stat(d)
		row("PrivateDevices", "stat "+d, errno(err))
	}
	_, err = os.ReadFile("/proc/1/status")
	row("ProtectProc=invisible", "read /proc/1/status", errno(err))
	ents, _ := os.ReadDir("/proc")
	pids := 0
	for _, e := range ents {
		if e.Name()[0] >= '0' && e.Name()[0] <= '9' {
			pids++
		}
	}
	row("ProtectProc=invisible", "numeric entries in /proc", fmt.Sprint(pids))
	_, err = os.ReadFile("/proc/net/tcp")
	row("ProtectProc=invisible", "read /proc/net/tcp", errno(err))
	_, err = os.ReadFile("/proc/self/mountinfo")
	row("ProtectProc=invisible", "read /proc/self/mountinfo", errno(err))
	_, err = os.ReadFile("/proc/meminfo")
	row("ProtectProc=invisible", "read /proc/meminfo", errno(err))
	row("ProtectKernelTunables", "write /proc/sys/vm/swappiness (open rw)", func() string {
		f, err := os.OpenFile("/proc/sys/vm/swappiness", os.O_WRONLY, 0)
		if err == nil {
			f.Close()
		}
		return errno(err)
	}())
	_, err = os.ReadFile("/proc/kallsyms")
	row("ProtectKernelTunables", "read /proc/kallsyms", errno(err))
	_, err = os.ReadFile("/sys/kernel/mm/transparent_hugepage/enabled")
	row("ProtectKernelTunables", "read thp setting in /sys", errno(err))
	row("ProtectKernelTunables", "create /sys/kernel/sd-probe", writeFile("/sys/kernel/sd-probe"))
	row("ProtectControlGroups", "create /sys/fs/cgroup/sd-probe", func() string {
		return errno(syscall.Mkdir("/sys/fs/cgroup/sd-probe", 0o755))
	}())
	_, _, e = syscall.Syscall(syscall.SYS_SYSLOG, 3, 0, 0)
	row("ProtectKernelLogs", "syslog(READ_ALL)", errnoOf(e))
	_, _, e = syscall.Syscall6(syscall.SYS_MOUNT, 0, 0, 0, 0, 0, 0)
	row("SystemCallFilter", "mount (@mount, not allowed)", errnoOf(e))
	ifs, err := net.Interfaces()
	row("AF_NETLINK", fmt.Sprintf("net.Interfaces (%d found)", len(ifs)), errno(err))
	rib, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, syscall.AF_INET)
	row("AF_NETLINK", fmt.Sprintf("route dump (%d bytes)", len(rib)), errno(err))
	_, err = os.Stat("/.dockerenv")
	row("container detection", "stat /.dockerenv (host: ENOENT expected)", errno(err))
	_, err = os.Stat("/run/.containerenv")
	row("container detection", "stat /run/.containerenv (host: ENOENT expected)", errno(err))
	for _, ns := range []string{"ipc", "mnt", "pid", "net", "user", "uts", "cgroup"} {
		l, err := os.Readlink("/proc/self/ns/" + ns)
		row("namespaces", "/proc/self/ns/"+ns, l+" "+errno(err))
	}
	var st syscall.Statfs_t
	row("V15 statfs", "statfs /var/lib/docker", errno(syscall.Statfs("/var/lib/docker", &st)))
	row("V15 statfs", "statfs /var/lib/docker/overlay2", errno(syscall.Statfs("/var/lib/docker/overlay2", &st)))
	row("V15 statfs", "statfs /var/lib (parent)", errno(syscall.Statfs("/var/lib", &st)))
	row("V15 statfs", "statfs /var/lib/docker/ (blocks)", func() string {
		if err := syscall.Statfs("/var/lib/docker", &st); err != nil {
			return "-"
		}
		return fmt.Sprint(st.Bavail*uint64(st.Bsize)>>20, " MiB avail")
	}())
}

func errnoOf(e syscall.Errno) string {
	if e == 0 {
		return "ok"
	}
	return e.Error()
}

func groups() []int {
	g, _ := os.Getgroups()
	return g
}
