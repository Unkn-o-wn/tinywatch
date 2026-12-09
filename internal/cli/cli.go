// Package cli implements the hc management commands (D9). Every command except
// `hc check` talks to a running server over the REST API at HC_URL / --url.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Exit codes (D9).
const (
	ExitOK    = 0 // success
	ExitFail  = 1 // check failed, health not OK, test notification failed
	ExitUsage = 2 // usage error
	ExitAPI   = 3 // server unreachable or API error
)

// DefaultURL is the server URL used when neither --url nor HC_URL is set.
const DefaultURL = "http://127.0.0.1:8080"

// Globals are the flags accepted anywhere on the command line (A17).
type Globals struct {
	URL  string
	JSON bool
}

// ExtractGlobals removes --url=V, --url V and --json from anywhere in args
// and returns them with the remaining arguments. HC_URL is the URL fallback.
func ExtractGlobals(args []string) (Globals, []string, error) {
	g := Globals{URL: os.Getenv("HC_URL")}
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			rest = append(rest, args[i:]...)
			i = len(args)
		case a == "--json" || a == "-json":
			g.JSON = true
		case a == "--url" || a == "-url":
			if i+1 >= len(args) {
				return g, nil, errors.New("flag needs an argument: --url")
			}
			i++
			g.URL = args[i]
		case strings.HasPrefix(a, "--url=") || strings.HasPrefix(a, "-url="):
			g.URL = a[strings.Index(a, "=")+1:]
		default:
			rest = append(rest, a)
		}
	}
	if g.URL == "" {
		g.URL = DefaultURL
	}
	g.URL = strings.TrimRight(g.URL, "/")
	return g, rest, nil
}

// App runs CLI commands against one server.
type App struct {
	Globals
	Out, Err io.Writer
	HTTP     *http.Client     // API client (30 s timeout by default)
	Now      func() time.Time // clock for relative times
}

// New returns an App writing to out and errw.
func New(g Globals, out, errw io.Writer) *App {
	return &App{Globals: g, Out: out, Err: errw, HTTP: &http.Client{Timeout: 30 * time.Second}, Now: time.Now}
}

// exitError carries an exit code and a message for stderr.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func usageErr(cmd, format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	if cmd != "" {
		msg = fmt.Sprintf("hc %s: %s\nRun 'hc %s --help' for usage.", cmd, msg, cmd)
	}
	return &exitError{ExitUsage, msg}
}

func failErr(format string, a ...any) error { return &exitError{ExitFail, fmt.Sprintf(format, a...)} }

// errHelp signals that help was printed and the command should exit 0.
var errHelp = errors.New("help requested")

// errSilentFail exits 1 without printing anything more.
var errSilentFail = &exitError{code: ExitFail}

// Run executes one command (args exclude the program name and global flags)
// and returns the process exit code.
func (a *App) Run(args []string) int {
	err := a.dispatch(args)
	if err == nil || errors.Is(err, errHelp) {
		return ExitOK
	}
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.msg != "" {
			fmt.Fprintln(a.Err, ee.msg)
		}
		return ee.code
	}
	fmt.Fprintln(a.Err, "hc:", err)
	return ExitAPI
}

type command func(a *App, args []string) error

var groups = map[string]map[string]command{
	"target": {
		"list": (*App).targetList, "show": (*App).targetShow, "add": (*App).targetAdd,
		"edit": (*App).targetEdit, "rm": (*App).targetRm, "check": (*App).targetCheck,
		"enable": (*App).targetEnable, "disable": (*App).targetDisable,
	},
	"channel": {
		"list": (*App).channelList, "show": (*App).channelShow, "add": (*App).channelAdd,
		"edit": (*App).channelEdit, "rm": (*App).channelRm, "test": (*App).channelTest,
	},
	"settings": {"show": (*App).settingsShow, "set": (*App).settingsSet},
	"config":   {"export": (*App).configExport, "import": (*App).configImport},
}

var topLevel = map[string]command{
	"health":    (*App).health,
	"status":    (*App).status,
	"incidents": (*App).incidents,
	"check":     (*App).localCheck,
}

func isHelp(s string) bool { return s == "-h" || s == "--help" || s == "-help" || s == "help" }

func (a *App) dispatch(args []string) error {
	if len(args) == 0 {
		PrintUsage(a.Err)
		return &exitError{code: ExitUsage}
	}
	name := args[0]
	if isHelp(name) {
		if len(args) > 1 {
			return a.dispatch(append(args[1:], "--help"))
		}
		PrintUsage(a.Out)
		return errHelp
	}
	if c, ok := topLevel[name]; ok {
		return c(a, args[1:])
	}
	if g, ok := groups[name]; ok {
		if len(args) < 2 {
			Help(a.Err, name, nil)
			return &exitError{code: ExitUsage}
		}
		if isHelp(args[1]) {
			Help(a.Out, name, nil)
			return errHelp
		}
		if c, ok := g[args[1]]; ok {
			return c(a, args[2:])
		}
		return usageErr(name, "unknown command %q", args[1])
	}
	switch name {
	case "serve", "demo", "version":
		return usageErr("", "hc %s must be run as the hc binary entry point", name)
	}
	return usageErr("", "hc: unknown command %q\nRun 'hc --help' for usage.", name)
}

// flagSet returns a silent ContinueOnError FlagSet for cmd.
func flagSet(cmd string) *flag.FlagSet {
	fs := flag.NewFlagSet("hc "+cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parse parses flags placed anywhere among the positionals (positionals
// first is the documented form) and checks the positional count (max < 0
// means unlimited). Everything after "--" is positional.
func (a *App) parse(cmd string, fs *flag.FlagSet, args []string, minPos, maxPos int) ([]string, error) {
	var tail []string
	for i, s := range args {
		if s == "--" {
			args, tail = args[:i], args[i+1:]
			break
		}
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				Help(a.Out, cmd, fs)
				return nil, errHelp
			}
			return nil, usageErr(cmd, "%v", err)
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
	pos = append(pos, tail...)
	if len(pos) < minPos || (maxPos >= 0 && len(pos) > maxPos) {
		return nil, usageErr(cmd, "expected %s, got %d argument(s)", argCount(minPos, maxPos), len(pos))
	}
	return pos, nil
}

func argCount(minPos, maxPos int) string {
	switch {
	case minPos == maxPos:
		return fmt.Sprintf("%d argument(s)", minPos)
	case maxPos < 0:
		return fmt.Sprintf("at least %d argument(s)", minPos)
	default:
		return fmt.Sprintf("%d to %d arguments", minPos, maxPos)
	}
}

// setFlags returns the names of the flags explicitly given.
func setFlags(fs *flag.FlagSet) map[string]bool {
	m := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { m[f.Name] = true })
	return m
}

// multiFlag is a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ", ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
