// Command fic is the CLI for Fatture in Cloud.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"sync/atomic"
	"syscall"

	"github.com/16bitsrl/fattureincloud-cli/internal/app"
	"github.com/16bitsrl/fattureincloud-cli/internal/cli"
)

// Set at build time: -ldflags "-X main.version=2.0.0 -X main.commit=abc123".
var (
	version = "dev"
	commit  = ""
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var received atomic.Value
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		s := <-sigs
		received.Store(s)
		cancel()
		// A second Ctrl-C exits at once.
		<-sigs
		os.Exit(app.ExitInterrupted)
	}()

	code := cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, cli.Build{Version: resolveVersion(), Commit: commit})
	if s, ok := received.Load().(os.Signal); ok {
		if s == syscall.SIGTERM {
			code = app.ExitTerminated
		} else {
			code = app.ExitInterrupted
		}
	}
	os.Exit(code)
}

// resolveVersion falls back to the module version for `go install` builds.
func resolveVersion() string {
	if version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		v := info.Main.Version
		if v != "" && v != "(devel)" {
			if v[0] == 'v' {
				v = v[1:]
			}
			return v
		}
	}
	return version
}
