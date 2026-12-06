//go:build m7aspike

// Command notify is the plan 0009 step 1 spike's throwaway sd_notify helper (V6). It
// speaks the notify protocol the way D7 and D8 describe, standard library only, so the
// unit's READY / EXTEND_TIMEOUT_USEC / timeout / exit 78 behaviour can be measured before
// step 2 writes the real internal/sdnotify. It is not the product's code.
//
//	notify ready   SECONDS         STATUS lines, READY=1 after SECONDS, then run until stopped
//	notify extend  SECONDS         EXTEND_TIMEOUT_USEC=60000000 every 20 s for SECONDS, then READY=1
//	notify stall   SECONDS         like extend, then stop talking and never send READY (systemd must time out)
//	notify exit    CODE            exit with CODE at once (78: not restarted; 1: restarted)
//	notify silent                  never notifies (Type=notify must time out)
package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func send(msg string) error {
	p := os.Getenv("NOTIFY_SOCKET")
	if p == "" {
		return fmt.Errorf("NOTIFY_SOCKET is not set")
	}
	if p[0] == '@' { // an abstract socket
		p = "\x00" + p[1:]
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: p, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte(msg))
	return err
}

func must(msg string) {
	if err := send(msg); err != nil {
		fmt.Fprintln(os.Stderr, "notify:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "%s sent %q\n", time.Now().Format("15:04:05.000"), msg)
}

func secs(s string) time.Duration {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		fmt.Fprintln(os.Stderr, "bad number")
		os.Exit(2)
	}
	return time.Duration(n) * time.Second
}

func stayUntilStopped() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	<-ch
	_ = send("STOPPING=1")
}

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "%s start, NOTIFY_SOCKET=%q\n", time.Now().Format("15:04:05.000"), os.Getenv("NOTIFY_SOCKET"))
	switch os.Args[1] {
	case "ready":
		must("STATUS=starting the proxy")
		time.Sleep(secs(os.Args[2]))
		must("READY=1\nSTATUS=ready")
		stayUntilStopped()
	case "extend", "stall":
		total := secs(os.Args[2])
		t0 := time.Now()
		must("STATUS=migrating 1 of 1\nEXTEND_TIMEOUT_USEC=60000000")
		for time.Since(t0) < total {
			time.Sleep(20 * time.Second)
			if time.Since(t0) < total {
				must("EXTEND_TIMEOUT_USEC=60000000")
			}
		}
		if os.Args[1] == "stall" {
			fmt.Fprintln(os.Stderr, "no more messages; waiting for systemd to time out")
			time.Sleep(10 * time.Minute)
			return
		}
		must("EXTEND_TIMEOUT_USEC=60000000")
		must("READY=1\nSTATUS=ready")
		stayUntilStopped()
	case "exit":
		code, _ := strconv.Atoi(os.Args[2])
		fmt.Fprintf(os.Stderr, "exiting %d\n", code)
		os.Exit(code)
	case "silent":
		time.Sleep(10 * time.Minute)
	}
}
