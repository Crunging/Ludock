// The command table supplies usage, validation and dispatch together. A typo
// in an option must fail before any change can reach the server.
package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/api"
)

type spec struct {
	name, args, options, summary string
	run                          func(*command) (object, error)
}

const scheduleFields = "time=HH:MM timezone=ZONE days=DAYS date=YYYY-MM-DD enabled=BOOL backup skip-backup command=TEXT announce=MINUTES wait-empty=MINUTES then=skip|run"

var commands = []spec{
	{"login", "USER", "password-stdin code-stdin", "Sign in, with a second factor when required", (*command).signIn},
	{"setup", "USER", "password-stdin setup-code-stdin", "Create the first administrator", (*command).signIn},
	{"join", "", "link-stdin password-stdin code-stdin", "Accept an invitation or a password reset link", (*command).signIn},
	{"logout", "", "", "End this session", (*command).account},
	{"account show", "", "", "Show your account and open sessions", (*command).account},
	{"account password", "", "current-stdin password-stdin", "Change your password and sign out other sessions", (*command).account},
	{"account revoke", "SESSION", "yes", "Sign out a session", (*command).account},
	{"account enroll", "", "", "Get the setup key for an authenticator app", (*command).account},
	{"account cancel-enrollment", "", "", "Cancel a pending enrollment", (*command).account},
	{"account enable-2fa", "", "current-stdin code-stdin", "Confirm enrollment and get the recovery codes once", (*command).account},
	{"account disable-2fa", "", "current-stdin", "Turn off two-factor sign-in", (*command).account},
	{"servers list", "", "search=TEXT state=STATE", "List servers you can see", (*command).servers},
	{"servers show", "SERVER", "", "Inspect a server, its controls and monitoring", (*command).servers},
	{"servers resources", "SERVER", "range=hour|6h|day", "Show CPU and memory samples", (*command).servers},
	{"servers discover", "", "", "List existing containers Ludock could manage", (*command).servers},
	{"servers add", "CONTAINER", "game=GAME yes", "Manage an existing container", (*command).servers},
	{"servers remove", "SERVER", "yes", "Stop managing a server, leaving it in Docker", (*command).servers},
	{"servers take-over", "MISSING REPLACEMENT", "yes", "Move history, sharing and schedules to a replacement", (*command).servers},
	{"servers name", "SERVER NAME", "", "Set a name or use an empty string to reset it", (*command).servers},
	{"servers address", "SERVER ADDRESS", "", "Set the join address or use an empty string to reset it", (*command).servers},
	{"servers note", "SERVER NOTE", "", "Set or clear the note for players", (*command).servers},
	{"servers confirm-change", "SERVER", "yes", "Resume sharing after a game or data change", (*command).servers},
	{"servers monitor", "SERVER", "enabled=BOOL maintenance=BOOL grace-seconds=N disk-alert=BOOL disk-percent=N memory-alert=BOOL memory-percent=N memory-minutes=N recover=BOOL stop-empty=BOOL empty-minutes=N", "Change only the supplied monitoring settings", (*command).servers},
	job(api.Start, "", "Start a server", ""),
	job(api.Stop, "warn", "Stop a server", "Stop %s and disconnect any players?"),
	job(api.Restart, "warn backup", "Restart a server, optionally taking a backup", "Restart %s and disconnect any players?"),
	{"servers image", "SERVER", "", "Inspect update availability and the last registry check", (*command).servers},
	{"servers check-update", "SERVER", "", "Check the image tag now", (*command).servers},
	job(api.Update, "warn recreate skip-backup confirm=NAME", "Pull and replace the image with a safety backup", "Update %s, replacing its container?"),
	{"players list", "SERVER", "", "Refresh the player count and names", (*command).players},
	{"players lists", "SERVER", "", "Read the ban list and allowlist", (*command).players},
	{"players kick", "SERVER PLAYER", "yes", "Disconnect a player", (*command).players},
	{"players ban", "SERVER PLAYER", "yes", "Ban an online player", (*command).players},
	{"players unban", "SERVER PLAYER", "yes", "Lift a ban", (*command).players},
	{"players allow", "SERVER PLAYER", "yes", "Add a player to the allowlist", (*command).players},
	{"players disallow", "SERVER PLAYER", "yes", "Remove a player from the allowlist", (*command).players},
	{"logs", "SERVER", "tail=N follow", "Show up to 500 log lines and optionally follow the game", (*command).stream},
	{"console game", "SERVER", "command=TEXT with-logs", "Send one command or read commands from standard input", (*command).stream},
	{"console shell", "SERVER", "command=TEXT with-logs", "Run commands in the server as an administrator", (*command).stream},
	{"files list", "SERVER", "root=ID path=PATH sort=ORDER limit=N search=TEXT", "List files and available data folders", (*command).files},
	{"files preview", "SERVER PATH", "root=ID", "Read text and its edit version", (*command).files},
	{"files save", "SERVER PATH INPUT", "root=ID version=VERSION yes", "Replace text from a local file or - for stdin", (*command).files},
	{"files upload", "SERVER INPUT...", "root=ID path=PATH replace yes", "Upload local files and directory trees", (*command).files},
	{"files download", "SERVER PATH OUTPUT", "root=ID", "Download a file or a folder, use - for stdout", (*command).files},
	{"files archive", "SERVER OUTPUT PATH...", "root=ID", "Download several items in a folder as a tar", (*command).files},
	{"files mkdir", "SERVER PATH", "root=ID", "Create a folder", (*command).files},
	{"files rename", "SERVER PATH NAME", "root=ID", "Rename an item in place", (*command).files},
	{"files move", "SERVER DESTINATION PATH...", "root=ID yes", "Move items to another folder in the same root", (*command).files},
	{"files delete", "SERVER PATH...", "root=ID yes", "Delete files or directories", (*command).files},
	{"files unpack", "SERVER PATH", "root=ID", "Unpack an archive into a new folder", (*command).files},
	{"backups list", "SERVER", "", "Show archives, check results and second copies", (*command).backups},
	{"backups preflight", "SERVER", "again", "Check whether a backup can run", (*command).backups},
	job(api.Backup, "warn", "Back up a game, stopping it while copying", "Back up %s, stopping it if running?"),
	job(api.CheckBackup, "", "Verify a backup", ""),
	{"backups browse", "SERVER BACKUP", "root=ID path=PATH search=TEXT limit=N copy", "Browse files in an archive", (*command).backups},
	{"backups download", "SERVER BACKUP OUTPUT", "root=ID path=PATH copy", "Save a tar or one file, use - for stdout", (*command).backups},
	{"backups keep", "SERVER BACKUP", "note=TEXT", "Protect a backup from automatic removal", (*command).backups},
	{"backups release", "SERVER BACKUP", "yes kept-at=MS", "Allow automatic removal again", (*command).backups},
	{"backups retry-copy", "SERVER BACKUP", "retry-at=MS", "Retry a failed second copy now", (*command).backups},
	{"backups delete", "SERVER BACKUP", "forget yes", "Remove a backup and its copies", (*command).backups},
	job(api.Restore, "root=ID path=PATH skip-backup data-moved confirm=NAME warn", "Restore a game or one archive item", "Replace the selected data on %s with this backup?"),
	job(api.UndoRestore, "", "Undo an interrupted restore", "Undo the interrupted restore on %s?"),
	{"schedules list", "SERVER", "", "List schedules and their results", (*command).schedules},
	{"schedules show", "SERVER ID", "", "Show one schedule, including the current revision", (*command).schedules},
	{"schedules preview", "SERVER ACTION", scheduleFields, "Preview timing and warnings without saving", (*command).schedules},
	{"schedules create", "SERVER ACTION", scheduleFields + " yes", "Schedule start, stop, backup, restart, update or command", (*command).schedules},
	{"schedules edit", "SERVER ID", scheduleFields + " action=ACTION revision=N yes", "Change the supplied fields, preserving the rest", (*command).schedules},
	{"schedules pause", "SERVER ID", "revision=N", "Pause a schedule", (*command).schedules},
	{"schedules resume", "SERVER ID", "revision=N yes", "Enable a paused schedule", (*command).schedules},
	{"schedules cancel-wait", "SERVER ID", "slot=SLOT yes", "Cancel only the run currently waiting for players", (*command).schedules},
	{"schedules delete", "SERVER ID", "yes", "Remove a schedule", (*command).schedules},
	{"sharing list", "SERVER", "", "List members and their permissions", (*command).sharing},
	{"sharing invite", "SERVER USER", "level=LEVEL capability=NAME... yes", "Create a member and share this server with them", (*command).sharing},
	{"sharing set", "SERVER USER", "level=LEVEL capability=NAME... yes", "Grant see, start, run, full or custom access", (*command).sharing},
	{"sharing remove", "SERVER USER", "yes", "Stop sharing with a member", (*command).sharing},
	{"activity list", "", "server=SERVER actor=NAME action=TEXT status=STATUS from=MS to=MS cursor=CURSOR audit operation=ID", "List visible work or the administrator audit log", (*command).activity},
	{"activity show", "ID", "", "Show an operation’s outcome", (*command).activity},
	{"activity wait", "ID", "", "Follow an operation until it finishes", (*command).activity},
	{"activity cancel", "ID", "yes", "Cancel queued work or a player warning", (*command).activity},
	{"attention", "", "", "See problems and work that needs attention", (*command).checklist},
	{"checklist list", "", "timezone=ZONE", "Show setup suggestions for this administrator", (*command).checklist},
	{"checklist backups", "SERVER...", "timezone=ZONE yes", "Set up nightly backups for the selected servers", (*command).checklist},
	{"checklist recovery", "SERVER...", "yes", "Enable automatic restart for the selected servers", (*command).checklist},
	{"checklist dismiss", "ITEM", "", "Hide a setup suggestion", (*command).checklist},
	{"checklist restore", "", "", "Bring back hidden suggestions", (*command).checklist},
	{"users list", "", "", "List accounts, roles and sign-in status", (*command).users},
	{"users show", "USER", "", "Show an account and its shared servers", (*command).users},
	{"users invite", "USER", "role=member|admin yes", "Create a user and print a one-time invite", (*command).users},
	{"users create", "USER", "role=member|admin password-stdin yes", "Create an account with a password", (*command).users},
	{"users access", "USER", "role=member|admin disabled=BOOL yes", "Change an account’s role or sign-in access", (*command).users},
	{"users link", "USER", "yes", "Issue a new invite or password reset link", (*command).users},
	{"users revoke-link", "USER", "yes", "Revoke an unused link", (*command).users},
	{"users reset-password", "USER", "password-stdin yes", "Replace a user’s password", (*command).users},
	{"users reset-2fa", "USER", "yes", "Turn off a user’s two-factor sign-in", (*command).users},
	{"users delete", "USER", "yes", "Delete an account", (*command).users},
	{"notifications list", "", "", "List destinations and recent delivery health", (*command).notifications},
	{"notifications show", "DESTINATION", "", "Show a destination without its saved secrets", (*command).notifications},
	{"notifications configure", "DESTINATION", "enabled=BOOL alert=TYPE... url-stdin topic-stdin token-stdin password-stdin clear-token chat-id=ID host=HOST port=PORT security=MODE username=NAME sender=EMAIL recipients=ADDRESSES yes", "Change a Discord, ntfy, Gotify, Telegram, email or webhook destination", (*command).notifications},
	{"notifications deliveries", "", "", "List recent deliveries and any errors", (*command).notifications},
	{"notifications test", "DESTINATION", "wait", "Send a test message", (*command).notifications},
	{"notifications result", "DESTINATION ID", "", "Check a test message", (*command).notifications},
	{"notifications retry", "ID", "", "Retry a failed delivery", (*command).notifications},
	{"settings show", "", "", "Read settings and supported backup folders", (*command).settings},
	{"settings connection", "HOST", "", "Set the default join address, or pass an empty string to clear it", (*command).settings},
	{"settings backups", "", "destination=FOLDER copy-to=FOLDER max-gib=GIB reserve-gib=GIB yes", "Change backup folders or space limits", (*command).settings},
	{"settings storage", "", "", "Show free space, coverage and Ludock’s own saves", (*command).settings},
	{"settings retry", "", "", "Retry saving or copying Ludock’s own data", (*command).settings},
	{"settings image-checks", "BOOL", "", "Turn image checks on or off", (*command).settings},
	{"settings upload-limit", "SIZE", "", "Limit file uploads or clear the limit with an empty string", (*command).settings},
	{"settings logging", "BOOL", "", "Toggle temporary verbose logging", (*command).settings},
	{"settings proxies", "", "trusted=ADDRESSES trust-current yes", "Replace trusted proxies, or trust only the current proxy", (*command).settings},
	{"system show", "", "", "Show Ludock version and Docker diagnostics", (*command).settings},
	{"system games", "", "", "List supported games, images and features", (*command).settings},
	{"system update-status", "", "", "Show the last image check and Ludock update", (*command).settings},
	{"system check-update", "", "", "Check for a newer Ludock image now", (*command).settings},
	{"system update", "", "yes", "Update Ludock and restart the service", (*command).settings},
	{"system dismiss", "ID", "", "Acknowledge a failed Ludock update", (*command).settings},
	{"health", "", "", "Check the service, database and Docker", (*command).health},
}

const globalOptions = "url=URL session=FILE json timeout=DURATION help"

type usageError string

func (e usageError) Error() string { return string(e) }
func usage(message string) error   { return usageError(message) }

func (s spec) usage() string {
	line := "ludock " + s.name
	if s.args != "" {
		line += " " + s.args
	}
	for _, flag := range strings.Fields(s.options) {
		line += " [--" + strings.Replace(flag, "=", " ", 1) + "]"
	}
	return line
}

var groupHelp = map[string]string{
	"servers":       "Find, inspect, start, stop and update games",
	"account":       "Manage passwords, two-factor sign-in and sessions",
	"players":       "List players, kick, ban and manage access",
	"console":       "Use the game console or an administrator shell",
	"files":         "Browse, edit and transfer server files",
	"backups":       "Create, check, download and restore archives",
	"schedules":     "Plan recurring work and one-time tasks",
	"sharing":       "Choose who can use each server",
	"activity":      "Inspect jobs and follow, cancel or audit work",
	"checklist":     "Review or apply setup suggestions",
	"users":         "Manage members, roles and invitations",
	"notifications": "Manage destinations and follow deliveries",
	"settings":      "Set addresses, backup folders, limits and logging",
	"system":        "Check Docker and update Ludock",
}

func help(topic string) error {
	found, serverArg := false, false
	if topic == "" {
		fmt.Println("Ludock  ·  Manage existing game servers")
		fmt.Println("\nUsage: ludock [options] COMMAND [arguments]")
	}
	last := ""
	for _, s := range commands {
		group, _, nested := strings.Cut(s.name, " ")
		if topic != "" && topic != s.name && topic != group {
			continue
		}
		found = true
		serverArg = serverArg || strings.Contains(s.args, "SERVER")
		switch {
		case topic == s.name:
			fmt.Printf("%s\n\nUsage: %s\n", s.summary, s.usage())
			opts := options(s.options)
			if _, ok := opts["key"]; ok {
				fmt.Println("\nUse --wait to follow the job through completion. If a connection drops,\nrepeat the command with the same --key to pick up the original job.")
			}
			if _, ok := opts["warn"]; ok {
				fmt.Println("Use --warn to give players a minute’s notice on supported games.")
			}
			if _, ok := opts["yes"]; ok {
				fmt.Println("Use --yes to confirm without a prompt.")
			}
		case nested && topic == "":
			if group != last {
				fmt.Printf("  %-25s %s\n", group, groupHelp[group])
			}
		default:
			fmt.Printf("  %-25s %s\n", strings.TrimSpace(s.name+" "+s.args), s.summary)
		}
		last = group
	}
	if !found {
		return usage("unknown command, see ludock --help")
	}
	if topic == "" {
		fmt.Println("\nUse ludock GROUP --help to see its commands.")
		fmt.Println("\nLocal commands: serve, healthcheck, recover USER, restore-data FILE, version")
		fmt.Println("\n  ludock login alex\n  ludock servers list\n  ludock backups create Oakheart --warn --wait")
	}
	fmt.Println("\n  --url URL           Ludock address ($LUDOCK_URL, default http://127.0.0.1:3000)\n  --session FILE      Private session ($LUDOCK_SESSION_FILE)\n  --json              Machine-readable output\n  --timeout DURATION  Stop waiting after a duration such as 10m\n  --help              Show help for a command")
	switch topic {
	case "files list":
		fmt.Println("\nFolders come first. Sort by name-asc, name-desc, size-asc, size-desc,\nmodified-asc or modified-desc. Use --limit to set the number of results.")
	case "files save":
		fmt.Println("\nUse the version from files preview --json to refuse changes to a newer file.")
	case "servers list":
		fmt.Println("\nUse --state with a Docker state such as running or exited.")
	case api.Update.Command:
		fmt.Println("\nUse --recreate to replace a container even if its image is current.\nSkipping the backup also requires the exact server name.")
	case "notifications configure":
		fmt.Println("\nChoose discord, ntfy, gotify, telegram, email or webhook. Read secrets one per line\nin URL, topic, token, password order, skipping omitted options. For webhooks\n--token-stdin reads the entire Authorization value. Omitted fields stay unchanged.\nRepeat --alert for problems, failures, results, images or players.")
	case "login", "join", "setup", "account password", "account enable-2fa":
		fmt.Println("\nPasswords and codes are prompted for privately. With --*-stdin, send each on its own line.\nThe link, setup code or current password comes first, then the password and any sign-in code.")
	case "schedules create", "schedules preview", "schedules edit":
		fmt.Println("\nTimes default to UTC. Use --date for one run, or --days mon,thu to repeat.\nUse --announce 5,1 to warn players. Use off to clear --announce or --wait-empty.")
	case "settings backups":
		fmt.Println("\nSee settings show for supported folders. Use an empty string with --copy-to to stop\nsecond copies, or with --max-gib to remove the total limit.")
	case "sharing set", "sharing invite":
		fmt.Println("\nUse --level see, start, run or full. For custom access, repeat --capability NAME.\nThe permissions array in ludock sharing list SERVER --json lists the available names.")
	case api.Restore.Command:
		fmt.Println("\nRestore one item with --root and --path. A whole restore always takes a safety backup\nand requires --confirm with the exact server name.")
	case "logs", "console game", "console shell":
		fmt.Println("\n--json streams one JSON object per line. Stop streaming with Ctrl+C.")
	}
	if topic != "" && serverArg {
		fmt.Println("\nUse a server’s name or ID. Use -- before arguments starting with a dash.")
	}
	return nil
}

func options(source string) map[string]string {
	result := map[string]string{}
	for _, f := range strings.Fields(source) {
		k, v, _ := strings.Cut(f, "=")
		result[k] = v
	}
	return result
}

func parse(args []string) (spec, *command, error) {
	flags := args
	if i := slices.Index(args, "--"); i >= 0 {
		flags = args[:i]
	}
	c := &command{flags: make(url.Values), in: bufio.NewReader(os.Stdin), json: slices.Contains(flags, "--json")}
	var positional []string
	// Options may precede the command, or follow its arguments.
	known := options(globalOptions)
	for _, s := range commands {
		for name, label := range options(s.options) {
			known[name] = label
		}
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if arg == "-h" {
			arg = "--help"
		}
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		key, value, explicit := strings.Cut(arg[2:], "=")
		label, ok := known[key]
		if !ok {
			return spec{}, c, usage("unknown option --" + key)
		}
		if label == "" {
			if explicit {
				return spec{}, c, usage("--" + key + " takes no value")
			}
			value = "true"
		} else if !explicit {
			i++
			if i == len(args) || strings.HasPrefix(args[i], "--") {
				return spec{}, c, usage("missing value for --" + key)
			}
			value = args[i]
		}
		c.flags.Add(key, value)
	}
	if len(positional) > 0 && positional[0] == "help" {
		c.flags.Set("help", "true")
		positional = positional[1:]
	}
	if len(positional) == 0 {
		return spec{}, c, help("")
	}
	n := 1
	group := positional[0]
	if len(positional) > 1 {
		for _, s := range commands {
			if strings.HasPrefix(s.name, group+" ") {
				n = 2
				break
			}
		}
	}
	name := strings.Join(positional[:n], " ")
	if c.flags.Has("help") {
		return spec{}, c, help(name)
	}
	for _, s := range commands {
		if s.name != name && s.name != name+" list" && s.name != name+" show" {
			continue
		}
		c.args, c.name = positional[n:], s.name
		allowed := options(globalOptions + " " + s.options)
		for flag, values := range c.flags {
			label, ok := allowed[flag]
			if !ok {
				return spec{}, c, usage("unsupported option --" + flag + " for " + s.name)
			}
			if len(values) > 1 && !strings.HasSuffix(label, "...") {
				return spec{}, c, usage("repeated option --" + flag)
			}
			if flag == "limit" {
				n, err := strconv.Atoi(values[0])
				if err != nil || n < 1 || n > api.MaxListing {
					return spec{}, c, usage(fmt.Sprintf("--limit needs a number from 1 to %d", api.MaxListing))
				}
			}
			if strings.Contains(label, "|") && !slices.Contains(strings.Split(label, "|"), values[0]) {
				return spec{}, c, usage("--" + flag + " must be one of " + strings.ReplaceAll(label, "|", ", "))
			}
			if label == "BOOL" && values[0] != "true" && values[0] != "false" {
				return spec{}, c, usage("--" + flag + " needs true or false")
			}
		}
		fields := strings.Fields(s.args)
		many := strings.HasSuffix(s.args, "...")
		if len(c.args) < len(fields) || !many && len(c.args) != len(fields) {
			return spec{}, c, usage("usage: " + s.usage())
		}
		return s, c, nil
	}
	if len(positional) == 1 {
		return spec{}, c, help(name)
	}
	return spec{}, c, usage("unknown command, see ludock --help")
}

// stopReason keeps what a command says about unfinished work, not Go's text.
func stopReason(err error, reason string) string {
	if waiting, ok := errors.AsType[*stoppedWaiting](err); ok {
		return reason + "; " + waiting.Error()
	}
	return reason
}

// Main returns 2 for an invalid invocation and 1 for a failed request or job.
func Main(ctx context.Context, args []string) int {
	s, c, err := parse(args)
	if err == nil && s.run == nil {
		return 0
	}
	if err == nil {
		err = c.run(ctx, s)
	}
	if err == nil {
		return 0
	}
	problem := api.Problem{Code: "CLIENT_ERROR", Message: err.Error()}
	status := 1
	var remote *failure
	var syntax usageError
	switch {
	case errors.As(err, &remote):
		problem = api.Problem(*remote)
	case errors.As(err, &syntax):
		problem.Code = "USAGE"
		status = 2
	case errors.Is(err, context.Canceled):
		problem = api.Problem{Code: "CANCELLED", Message: stopReason(err, "cancelled")}
	case errors.Is(err, context.DeadlineExceeded):
		problem = api.Problem{Code: "TIMEOUT", Message: stopReason(err, "timed out")}
	}
	if c.json {
		json.NewEncoder(os.Stderr).Encode(api.Failure{Error: problem})
	} else {
		fmt.Fprintln(os.Stderr, "ludock:", clean(problem.Message))
	}
	return status
}

func (c *command) run(ctx context.Context, s spec) error {
	if limit := c.flags.Get("timeout"); limit != "" {
		d, err := time.ParseDuration(limit)
		if err != nil || d <= 0 {
			return usage("--timeout needs a positive duration such as 10m")
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	c.ctx = ctx
	var err error
	c.client, err = newClient(cmp.Or(c.flags.Get("url"), os.Getenv("LUDOCK_URL"), "http://127.0.0.1:3000"), cmp.Or(c.flags.Get("session"), os.Getenv("LUDOCK_SESSION_FILE")))
	if err != nil {
		return err
	}
	switch c.name {
	case "login", "setup", "join", "health":
	default:
		if err = c.load(); err != nil {
			return err
		}
	}
	result, err := s.run(c)
	if result != nil {
		if outputErr := c.print(result); err == nil {
			err = outputErr
		}
	}
	return err
}
