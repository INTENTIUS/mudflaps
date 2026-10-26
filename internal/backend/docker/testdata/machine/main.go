// Command machine is the workload of the docker backend's integration tests:
// a static binary that serves until it is told to stop, plus the few commands
// the tests exec in it (its image is FROM scratch, so there is no shell).
//
//	machine [serve]          run until SIGTERM or SIGINT (then exit 0);
//	                         CRASH_AFTER=<duration> CRASH_CODE=<n> exit early
//	machine echo ARGS…       print ARGS to stdout
//	machine stderr ARGS…     print ARGS to stderr
//	machine exit N           exit with code N
//	machine cat PATH         print a file
//	machine write PATH TEXT  write a file
//	machine env NAME         print an environment variable
package main

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 || args[0] == "serve" {
		serve()
		return
	}
	switch {
	case args[0] == "echo":
		fmt.Println(strings.Join(args[1:], " "))
	case args[0] == "stderr":
		fmt.Fprintln(os.Stderr, strings.Join(args[1:], " "))
	case args[0] == "exit" && len(args) == 2:
		code, _ := strconv.Atoi(args[1])
		os.Exit(code)
	case args[0] == "cat" && len(args) == 2:
		data, err := os.ReadFile(args[1])
		if err != nil {
			fail(err)
		}
		_, _ = os.Stdout.Write(data)
	case args[0] == "write" && len(args) == 3:
		if err := os.WriteFile(args[1], []byte(args[2]), 0o644); err != nil {
			fail(err)
		}
	case args[0] == "env" && len(args) == 2:
		fmt.Println(os.Getenv(args[1]))
	default:
		fail(fmt.Errorf("unknown command %q", strings.Join(args, " ")))
	}
}

// serve waits for SIGTERM or SIGINT, or exits on its own after CRASH_AFTER
// with CRASH_CODE. As PID 1 it ignores the signals it does not handle.
func serve() {
	if after := os.Getenv("CRASH_AFTER"); after != "" {
		d, err := time.ParseDuration(after)
		if err != nil {
			fail(err)
		}
		code, _ := strconv.Atoi(os.Getenv("CRASH_CODE"))
		time.AfterFunc(d, func() { os.Exit(code) })
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	os.Exit(0)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "machine:", err)
	os.Exit(2)
}
