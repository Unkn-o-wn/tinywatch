package cli

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"strings"
)

const usageText = `hc - tiny self-hosted health checker (server, web UI and CLI in one binary)

Usage:
  hc [global flags] <command> [arguments] [flags]

Server:
  serve                                  start the server (API + UI + monitor)
  demo [--listen :8081]                  run the toggleable demo target
  version                                print the version
  health                                 GET <url>/health; exit 0 if 200, else 1

Monitoring:
  status                                 table of all targets and their state
  incidents [--open] [--target T] [--limit 50]
  check <address> [target flags]         one-off local check (no server needed)

Targets:
  target list | show <ref> | rm <ref>
  target add <name> <address> [target flags]
  target edit <ref> [--address A] [target flags]  only the given flags change
  target check <ref>                     probe now via the server (state unchanged)
  target enable <ref> | disable <ref>

Channels:
  channel list | show <ref> | rm <ref> | test <ref>
  channel add <name> <type> [--provider P] [--set key=value]... [--default]
  channel edit <ref> [--set key=value]... [--default=true|false] [--enabled=true|false]

Settings and config:
  settings show
  settings set key=value [key=value...]
  config export [--include-secrets] [-o file]
  config import <file>                   merge by name

<ref> is a numeric id or a name. Run 'hc <command> --help' for details.

Examples:
  hc target add api https://api.example.com --json-path status --json-value UP
  hc target add db 10.0.0.5:5432 --type tcp --interval 30s
  hc channel add ops telegram --set bot_token=@env:TG_TOKEN --set chat_id=123456 --default
  hc channel test ops
  hc check https://example.com --path "" --timeout 5s
  hc status --url http://10.0.0.2:8080
` + globalText + exitText

const globalText = `
Global flags (accepted anywhere on the command line):
  --url URL   server URL (default $HC_URL or ` + DefaultURL + `)
  --json      print the raw API JSON response
`

const exitText = `
Exit codes: 0 ok, 1 check/health/test failed, 2 usage error, 3 server unreachable or API error.
`

type helpText struct{ usage, desc, examples string }

var helps = map[string]helpText{
	"serve": {"hc serve", "Start the server: REST API, web UI, monitor and notification dispatcher.\nConfigured by HC_LISTEN, HC_DB, HC_SEED_FILE, HC_ALLOWED_HOSTS, HC_LOG_LEVEL, HC_LOG_FORMAT.",
		"HC_LISTEN=127.0.0.1:8080 HC_DB=./data/hc.db hc serve"},
	"demo": {"hc demo [--listen :8081]", "Serve a toggleable health endpoint for demos: GET /health is 200 {\"status\":\"UP\"}\nor 503 {\"status\":\"DOWN\"}; POST /down, /up, /toggle change it; GET / has buttons.",
		"hc demo --listen 127.0.0.1:8081\ncurl -X POST http://127.0.0.1:8081/down"},
	"version": {"hc version", "Print the hc version.", "hc version"},
	"health": {"hc health", "GET <url>/health with a 3 s timeout. Exit 0 on HTTP 200, otherwise 1.\nUsed as the Docker healthcheck.",
		"hc health --url http://127.0.0.1:8080"},
	"status": {"hc status", "Show every target: NAME STATE LATENCY UPTIME24H LAST-CHECK SINCE.", "hc status\nhc status --json"},
	"incidents": {"hc incidents [--open] [--target <ref>] [--limit 50]", "List incidents (open first) with their alerts as kind>channel:status.",
		"hc incidents --open\nhc incidents --target api --limit 10"},
	"check": {"hc check <address> [target flags]", "Run one probe from this host without a server or DB. Prints the result;\nexit 0 if it succeeds, 1 if it fails.",
		"hc check api.internal:8080\nhc check https://example.com --path \"\" --expect 200-399\nhc check db.internal:5432 --type tcp --timeout 3s\nhc check example.com --type tls --expiry-days 30\nhc check 10.0.0.1 --type icmp"},
	"target":         {"hc target <list|show|add|edit|rm|check|enable|disable> ...", "Manage monitored targets. Run 'hc target <command> --help' for details.", "hc target list\nhc target add api https://api.example.com\nhc target disable api"},
	"target list":    {"hc target list", "List targets.", "hc target list"},
	"target show":    {"hc target show <ref>", "Show one target with its effective (resolved) settings.", "hc target show api\nhc target show 3 --json"},
	"target add":     {"hc target add <name> <address> [target flags]", "Create a target. Names: letters, digits, '.', '_' and '-', up to 64, not all digits.\nThe http address gets --path (default /health) appended.", "hc target add api https://api.example.com\nhc target add web https://example.com --path \"\" --keyword Welcome\nhc target add api2 http://10.0.0.7:8080 --json-path status --json-value UP --channels ops,sms\nhc target add db 10.0.0.5:5432 --type tcp --interval 30s --failures 2\nhc target add cert example.com --type tls --expiry-days 21"},
	"target edit":    {"hc target edit <ref> [--address A] [target flags]", "Change a target. Only the given flags change; \"inherit\" resets an override\nto the global setting; --channels \"\" uses the default channels. --header K:V adds or replaces a header,\n--header K: (empty value) removes it; other headers are kept.", "hc target edit api --interval 30s --reminder 1h\nhc target edit api --header 'X-Debug:' \nhc target edit db --type tcp --address 10.0.0.5:5432\nhc target edit api --timeout inherit\nhc target edit api --channels \"\""},
	"target rm":      {"hc target rm <ref>", "Delete a target with its history.", "hc target rm api"},
	"target check":   {"hc target check <ref>", "Probe a target now on the server. Not stored; the state is unchanged.\nExit 0 if it succeeds, 1 if it fails.", "hc target check api"},
	"target enable":  {"hc target enable <ref>", "Resume monitoring a target.", "hc target enable api"},
	"target disable": {"hc target disable <ref>", "Pause a target. An open incident is closed without a RECOVERED message.", "hc target disable api"},
	"channel":        {"hc channel <list|show|add|edit|rm|test> ...", "Manage notification channels: telegram, email, viber, sms, webhook, log.\nRun 'hc channel <command> --help' for details.", "hc channel list\nhc channel test ops"},
	"channel list":   {"hc channel list", "List channels.", "hc channel list"},
	"channel show":   {"hc channel show <ref>", "Show one channel. Secrets are shown as ********.", "hc channel show ops"},
	"channel add": {"hc channel add <name> <type> [--provider P] [--set key=value]... [--default]",
		"Create a channel. Types and config keys (* = required, (S) = secret):\n" +
			"  telegram           *bot_token(S) *chat_id\n" +
			"  email              *host port=587 username password(S) *from *to tls_mode=starttls|tls|none\n" +
			"  viber (turbosms)   *token(S) *sender *recipients\n" +
			"  viber --provider bot  *auth_token(S) *receiver sender_name\n" +
			"  sms (turbosms)     *token(S) *sender *recipients\n" +
			"  sms --provider twilio *account_sid *auth_token(S) *from *to\n" +
			"  webhook            *url headers.K=V(S)\n" +
			"  log                (none)\n" +
			"Every HTTP provider also accepts api_base. Write secrets as @env:VAR to keep\nthem out of shell history.",
		"hc channel add ops telegram --set bot_token=@env:TG_TOKEN --set chat_id=123456789 --default\n" +
			"hc channel add mail email --set host=smtp.gmail.com --set username=me@gmail.com --set password=@env:SMTP_PASS --set from=me@gmail.com --set to=ops@example.com\n" +
			"hc channel add sms sms --set token=@env:TURBOSMS_TOKEN --set sender=MyBrand --set recipients=380671234567\n" +
			"hc channel add sms-us sms --provider twilio --set account_sid=AC123 --set auth_token=@env:TWILIO_TOKEN --set from=+15550001111 --set to=+15552223333\n" +
			"hc channel add hook webhook --set url=https://hooks.example.com/hc --set headers.Authorization=@env:HOOK_AUTH"},
	"channel edit": {"hc channel edit <ref> [--set key=value]... [--default=true|false] [--enabled=true|false]",
		"Change a channel. --set changes only the given config keys; --set key= clears it.", "hc channel edit ops --set chat_id=-100123456\nhc channel edit demo-mail --enabled=true\nhc channel edit ops --default=false"},
	"channel rm":    {"hc channel rm <ref>", "Delete a channel.", "hc channel rm ops"},
	"channel test":  {"hc channel test <ref>", "Send a test notification now. Exit 0 if delivered, 1 if the provider failed.", "hc channel test ops"},
	"settings":      {"hc settings <show|set> ...", "Show or change global settings.", "hc settings show\nhc settings set default_interval_s=30"},
	"settings show": {"hc settings show", "Show global settings.", "hc settings show"},
	"settings set": {"hc settings set key=value [key=value...]",
		"Change global settings. Keys: default_interval_s (10-86400), default_timeout_s (1-60),\ndefault_failure_threshold (1-10), default_success_threshold (1-10), default_reminder_m\n(0 or 5-10080), retention_days (1-365), incident_retention_days (7-3650), timezone\n(IANA name), instance_name (0-40 chars).",
		"hc settings set default_interval_s=30 default_timeout_s=5\nhc settings set timezone=Europe/Kyiv instance_name=prod-vpc"},
	"config":        {"hc config <export|import> ...", "Export or import the configuration as JSON.", "hc config export -o backup.json\nhc config import backup.json"},
	"config export": {"hc config export [--include-secrets] [-o file]", "Export settings, channels and targets as JSON. Secrets are masked unless\n--include-secrets is given.", "hc config export > config.json\nhc config export --include-secrets -o full.json"},
	"config import": {"hc config import <file>", "Import a config export. Channels and targets are merged by name (upsert);\nthe import is rejected as a whole if anything is invalid.", "hc config import config.json"},
}

// PrintUsage writes the top-level usage.
func PrintUsage(w io.Writer) { fmt.Fprint(w, usageText) }

// Help writes the help of cmd ("target add", "serve", ...): usage line,
// description, flags (when fs is given), examples and the global flags.
func Help(w io.Writer, cmd string, fs *flag.FlagSet) {
	h, ok := helps[cmd]
	if !ok {
		PrintUsage(w)
		return
	}
	fmt.Fprintf(w, "Usage:\n  %s\n\n%s\n", h.usage, h.desc)
	if fs != nil {
		var buf bytes.Buffer
		fs.SetOutput(&buf)
		fs.PrintDefaults()
		fs.SetOutput(io.Discard)
		if buf.Len() > 0 {
			fmt.Fprintf(w, "\nFlags:\n%s", buf.String())
		}
	}
	if h.examples != "" {
		fmt.Fprintf(w, "\nExamples:\n  %s\n", strings.ReplaceAll(h.examples, "\n", "\n  "))
	}
	fmt.Fprint(w, globalText)
}
