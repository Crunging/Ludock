package cli

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/identity"
)

// Resolve an exact logical ID or a unique display name only among servers
// visible to this session. Always send the revision from the confirmation.
func (c *command) server(name string) (object, error) { return c.lookup(name, false) }

func (c *command) lookup(name string, details bool) (object, error) {
	// A removed server can still have archives. Its ID is in the storage
	// report, but the dashboard deliberately leaves it out.
	if identity.ValidID(name) {
		return c.get("/servers/"+strings.ToLower(name), nil)
	}
	list, err := c.get("/servers", nil)
	if err != nil {
		return nil, err
	}
	match, err := find(items(list), name, "name")
	if err != nil {
		return nil, err
	}
	if details {
		return c.get(serverPath(match), nil)
	}
	match["stale"] = list["stale"]
	return match, nil
}

func serverPath(server object) string { return "/servers/" + api.Segment(field(server, "id")) }

func (c *command) servers() (object, error) {
	switch c.name {
	case "servers list":
		return c.get("/servers", c.fields("state", "search"))
	case "servers discover":
		return c.get("/unmanaged", nil)
	case "servers add":
		list, err := c.get("/unmanaged", nil)
		if err != nil {
			return nil, err
		}
		found, err := find(items(list), c.args[0], "name")
		if err != nil {
			return nil, err
		}
		if err := c.confirm(fmt.Sprintf("Manage %q with its existing data and any saved sharing?", found["name"])); err != nil {
			return nil, err
		}
		return c.post("/servers/add", url.Values{"container": {field(found, "id")}, "game": {cmp.Or(c.flags.Get("game"), field(found, "game"))}})
	}
	detailed := c.name == "servers show" || c.name == "servers address" || c.name == "servers note" || c.name == "servers name" || c.name == "servers monitor"
	server, err := c.lookup(c.args[0], detailed)
	if err != nil {
		return nil, err
	}
	base, name := serverPath(server), field(server, "name")
	switch c.name {
	case "servers show":
		return server, nil
	case "servers resources":
		return c.get(base+"/resources", c.fields("range"))
	case "servers image":
		return c.get(base+"/update", nil)
	case "servers check-update":
		return c.post(base+"/update-check", nil)
	case "servers remove":
		if err := c.confirm("Stop managing " + name + "? The container stays in Docker."); err != nil {
			return nil, err
		}
		return c.post(base+"/remove", nil)
	case "servers confirm-change":
		if err := c.confirm("Resume sharing " + name + " after its game or data changed?"); err != nil {
			return nil, err
		}
		return c.post(base+"/confirm-change", url.Values{"bindingRevision": {field(server, "bindingRevision")}})
	case "servers take-over":
		to, err := c.server(c.args[1])
		if err != nil {
			return nil, err
		}
		if err := c.confirm("Move sharing, schedules, history and backups from " + name + " to " + field(to, "name") + "?"); err != nil {
			return nil, err
		}
		return c.post(base+"/take-over", url.Values{"fromRevision": {field(server, "bindingRevision")}, "to": {field(to, "id") + "/" + field(to, "bindingRevision")}})
	case "servers name", "servers address", "servers note", "servers monitor":
		detail := server
		form := url.Values{"bindingRevision": {field(detail, "bindingRevision")}}
		switch c.name {
		case "servers name":
			form.Set("previousName", field(detail, "customName"))
			form.Set("name", c.args[1])
			return c.post(base+"/name", form)
		case "servers address":
			form.Set("previousAddress", field(detail, "savedAddress"))
			form.Set("address", c.args[1])
			return c.post(base+"/join-address", form)
		case "servers note":
			form.Set("previousNote", strconv.Quote(field(detail, "note")))
			form.Set("note", c.args[1])
			return c.post(base+"/player-note", form)
		default:
			settings, _ := detail["monitoring"].(object)
			form = mergeFlags(settings, c.fields("enabled", "maintenance", "grace-seconds", "disk-alert", "disk-percent", "memory-alert", "memory-percent", "memory-minutes", "recover", "stop-empty", "empty-minutes"))
			if len(form) == 0 {
				return settings, nil
			}
			form.Set("recoverOffered", "true")
			return c.post(base+"/availability", form)
		}
	}
	return nil, usage("unknown server command")
}

// Command options use dashes. The HTTP contract uses lower camel case.
func camel(name string) string {
	var b strings.Builder
	upper := false
	for _, r := range name {
		if r == '-' {
			upper = true
			continue
		}
		if upper {
			r = unicode.ToUpper(r)
			upper = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (c *command) fields(names ...string) url.Values {
	form := url.Values{}
	for _, key := range names {
		if c.flags.Has(key) {
			form[camel(key)] = c.flags[key]
		}
	}
	return form
}

// Only merge the flat, editable fields of a settings section.
func mergeFlags(saved object, changes url.Values) url.Values {
	if len(changes) == 0 {
		return nil
	}
	for k := range saved {
		if !changes.Has(k) {
			changes.Set(k, field(saved, k))
		}
	}
	return changes
}

func job(route api.JobRoute, options, summary, confirmation string) spec {
	args := "SERVER"
	if route == api.CheckBackup || route == api.Restore {
		args += " BACKUP"
	}
	options += " wait key=KEY"
	if confirmation != "" {
		options += " yes"
	}
	return spec{route.Command, args, options, summary, func(c *command) (object, error) {
		return c.submit(route, confirmation)
	}}
}

func (c *command) submit(route api.JobRoute, confirmation string) (object, error) {
	server, err := c.server(c.args[0])
	if err != nil {
		return nil, err
	}
	name := field(server, "name")
	confirmName := func() (string, error) {
		if server, err = c.get(serverPath(server), nil); err != nil {
			return "", err
		}
		return c.confirmName(name, field(server, "name"))
	}
	var archive string
	form := url.Values{}
	switch route {
	case api.Restart:
		if c.flags.Has("backup") {
			form.Set("createBackup", "true")
		}
	case api.Update:
		form.Set("forceRecreate", c.flags.Get("recreate"))
		form.Set("createBackup", strconv.FormatBool(!c.flags.Has("skip-backup")))
		if c.flags.Has("skip-backup") {
			typed, err := confirmName()
			if err != nil {
				return nil, err
			}
			form.Set("skipBackupConfirmation", typed)
		}
	case api.CheckBackup:
		archive = c.args[1]
	case api.Restore:
		form.Set("backupId", c.args[1])
		form.Set("dataMoved", c.flags.Get("data-moved"))
		if c.flags.Has("root") || c.flags.Has("path") {
			if c.flags.Get("root") == "" || c.flags.Get("path") == "" {
				return nil, usage("use both --root and --path to restore an item")
			}
			form.Set("root", c.flags.Get("root"))
			form.Set("item", c.flags.Get("path"))
			form.Set("createBackup", strconv.FormatBool(!c.flags.Has("skip-backup")))
		} else {
			if c.flags.Has("skip-backup") {
				return nil, usage("a whole restore always takes a safety backup")
			}
			typed, err := confirmName()
			if err != nil {
				return nil, err
			}
			form.Set("confirmation", typed)
		}
	}
	if confirmation != "" {
		if err := c.confirm(fmt.Sprintf(confirmation, name)); err != nil {
			return nil, err
		}
	}
	form.Set("bindingRevision", field(server, "bindingRevision"))
	form.Set("expectedStopped", strconv.FormatBool(server["state"] != "running"))
	if c.flags.Has("warn") {
		form.Set("warnPlayers", "true")
	}
	if c.flags.Has("key") {
		form.Set("requestKey", c.flags.Get("key"))
	}
	job, err := c.post(route.Path(field(server, "id"), archive), form)
	if err != nil {
		return nil, err
	}
	if c.flags.Has("wait") {
		return c.wait(job)
	}
	return job, jobError(job)
}

func jobError(job object) error {
	switch field(job, "status") {
	case "failed", "interrupted", "cancelled", "skipped":
		return &failure{Code: "OPERATION_FAILED", Message: fmt.Sprintf("operation %s %s", field(job, "id"), cmp.Or(field(job, "problem"), field(job, "status")))}
	}
	return nil
}

// stoppedWaiting ends --wait early, which doesn't cancel the operation.
type stoppedWaiting struct {
	id  string
	err error
}

func (e *stoppedWaiting) Error() string { return "operation " + e.id + " keeps running in Ludock" }
func (e *stoppedWaiting) Unwrap() error { return e.err }

func (c *command) wait(job object) (object, error) {
	id := field(job, "id")
	if id == "" {
		return nil, errors.New("missing operation ID in Ludock’s response")
	}
	last := ""
	for job["status"] == "queued" || job["status"] == "running" {
		phase := cmp.Or(field(job, "phase"), field(job, "status"))
		if !c.json && phase != last {
			fmt.Fprintf(os.Stderr, "%s  %s\n", clean(id), clean(phase))
			last = phase
		}
		select {
		case <-c.ctx.Done():
			return job, &stoppedWaiting{id, c.ctx.Err()}
		case <-time.After(time.Second):
		}
		next, err := c.get("/activity/"+api.Segment(id), nil)
		if err != nil && c.ctx.Err() != nil {
			return job, &stoppedWaiting{id, c.ctx.Err()}
		}
		if err != nil {
			return job, err
		}
		job = next
	}
	return job, jobError(job)
}

func (c *command) activity() (object, error) {
	if c.name == "activity list" {
		query := c.fields("actor", "action", "status", "from", "to", "cursor")
		if c.flags.Has("audit") {
			query.Set("show", "everything")
		}
		if c.flags.Has("operation") {
			if !c.flags.Has("audit") {
				return nil, usage("--operation requires --audit")
			}
			query.Set("operationId", c.flags.Get("operation"))
		}
		if c.flags.Has("server") {
			s, err := c.server(c.flags.Get("server"))
			if err != nil {
				return nil, err
			}
			query.Set("serverId", field(s, "id"))
		}
		return c.get("/activity", query)
	}
	job, err := c.get("/activity/"+api.Segment(c.args[0]), nil)
	if err != nil {
		return nil, err
	}
	switch c.name {
	case "activity wait":
		return c.wait(job)
	case "activity cancel":
		if err := c.confirm("Cancel " + field(job, "kind") + " on " + field(job, "server") + "?"); err != nil {
			return nil, err
		}
		return c.post("/servers/"+api.Segment(field(job, "serverId"))+"/operations/"+api.Segment(field(job, "id"))+"/cancel", nil)
	}
	return job, nil
}

func (c *command) players() (object, error) {
	server, err := c.server(c.args[0])
	if err != nil {
		return nil, err
	}
	base := serverPath(server)
	switch c.name {
	case "players list":
		return c.get(base+"/players", nil)
	case "players lists":
		return c.get(base+"/player-lists", nil)
	}
	action := strings.TrimPrefix(c.name, "players ")
	name := c.args[1]
	fields := url.Values{"player": {name}}
	if action == "kick" || action == "ban" {
		roster, err := c.get(base+"/players", nil)
		if err != nil {
			return nil, err
		}
		keys, _ := roster["keys"].(object)
		fields.Set("key", field(keys, name))
	}
	if err := c.confirm(fmt.Sprintf("%s %q on %s?", action, name, server["name"])); err != nil {
		return nil, err
	}
	return c.post(base+"/players/"+action, fields)
}
