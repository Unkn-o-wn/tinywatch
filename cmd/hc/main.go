// Command hc is health_check: server (API + UI + monitor), demo target and
// CLI in one binary (D1, D9).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	_ "time/tzdata" // IANA zones for the timezone setting on distroless (N3)

	"healthcheck/internal/app"
	"healthcheck/internal/check"
	"healthcheck/internal/cli"
	"healthcheck/internal/demo"
)

// version is set at build time: -ldflags "-X main.version=...".
var version = "dev"

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	check.UserAgent = "health_check/" + version
	g, rest, err := cli.ExtractGlobals(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hc: %v\n", err)
		return cli.ExitUsage
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "serve":
			return serve(rest[1:])
		case "demo":
			return runDemo(rest[1:])
		case "version":
			if code, ok := parseOnly("version", flag.NewFlagSet("hc version", flag.ContinueOnError), rest[1:]); !ok {
				return code
			}
			fmt.Println("hc " + version)
			return cli.ExitOK
		}
	}
	return cli.New(g, os.Stdout, os.Stderr).Run(rest)
}

// parseOnly parses flags for the commands main owns; ok is false when the
// command must exit with code (help printed or usage error).
func parseOnly(cmd string, fs *flag.FlagSet, args []string) (code int, ok bool) {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			cli.Help(os.Stdout, cmd, fs)
			return cli.ExitOK, false
		}
		fmt.Fprintf(os.Stderr, "hc %s: %v\nRun 'hc %s --help' for usage.\n", cmd, err, cmd)
		return cli.ExitUsage, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "hc %s: unexpected argument %q\nRun 'hc %s --help' for usage.\n", cmd, fs.Arg(0), cmd)
		return cli.ExitUsage, false
	}
	return 0, true
}

func serve(args []string) int {
	if code, ok := parseOnly("serve", flag.NewFlagSet("hc serve", flag.ContinueOnError), args); !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := app.ConfigFromEnv()
	cfg.Version = version
	if err := app.Serve(ctx, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "hc serve: %v\n", err)
		return 1
	}
	return 0
}

func runDemo(args []string) int {
	fs := flag.NewFlagSet("hc demo", flag.ContinueOnError)
	listen := fs.String("listen", ":8081", "listen address")
	if code, ok := parseOnly("demo", fs, args); !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "hc demo: serving on %s (GET /health, POST /down /up /toggle)\n", *listen)
	if err := demo.ListenAndServe(ctx, *listen); err != nil {
		fmt.Fprintf(os.Stderr, "hc demo: %v\n", err)
		return 1
	}
	return 0
}
