package cli

import (
	"cmp"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/api"
)

func (c *command) schedules() (object, error) {
	server, err := c.server(c.args[0])
	if err != nil {
		return nil, err
	}
	path := serverPath(server) + "/schedules"
	if c.name == "schedules list" {
		return c.get(path, nil)
	}
	if c.name == "schedules create" || c.name == "schedules preview" {
		form, err := c.scheduleForm(c.args[1], nil)
		if err != nil {
			return nil, err
		}
		if c.name == "schedules preview" {
			return c.post(path+"/preview", form)
		}
		if err := c.confirm("Schedule " + c.args[1] + " on " + field(server, "name") + "?"); err != nil {
			return nil, err
		}
		return c.post(path, form)
	}
	all, err := c.get(path, nil)
	if err != nil {
		return nil, err
	}
	current, err := find(items(all), c.args[1], "")
	if err != nil {
		return nil, err
	}
	if c.name == "schedules show" {
		return current, nil
	}
	path += "/" + api.Segment(field(current, "id"))
	revision := cmp.Or(c.flags.Get("revision"), field(current, "revision"))
	if c.name != "schedules pause" {
		if err := c.confirm(fmt.Sprintf("%s the %s schedule on %s?", strings.TrimPrefix(c.name, "schedules "), current["action"], server["name"])); err != nil {
			return nil, err
		}
	}
	switch c.name {
	case "schedules delete":
		return c.post(path+"/delete", nil)
	case "schedules cancel-wait":
		return c.post(path+"/cancel-wait", url.Values{"slot": {cmp.Or(c.flags.Get("slot"), field(current, "slot"))}})
	case "schedules edit":
		input, _ := current["input"].(object)
		form, err := c.scheduleForm(cmp.Or(c.flags.Get("action"), field(input, "action")), input)
		if err != nil {
			return nil, err
		}
		form.Set("revision", revision)
		return c.post(path, form)
	default:
		return c.post(path+"/toggle", url.Values{"revision": {revision}, "enabled": {strconv.FormatBool(c.name == "schedules resume")}})
	}
}

func (c *command) scheduleForm(action string, saved object) (url.Values, error) {
	if c.flags.Has("days") && c.flags.Has("date") {
		return nil, usage("choose --days for a repeating schedule or --date for a single run")
	}
	if c.flags.Has("skip-backup") && c.flags.Has("backup") {
		return nil, usage("choose --backup or --skip-backup")
	}
	if action != "restart" && action != "update" && (c.flags.Has("backup") || c.flags.Has("skip-backup")) {
		return nil, usage("only a restart or update can back up first")
	}
	form := url.Values{"action": {action}, "time": {cmp.Or(c.flags.Get("time"), field(saved, "time"))}, "timezone": {cmp.Or(c.flags.Get("timezone"), field(saved, "timezone"), "UTC")}, "enabled": {cmp.Or(c.flags.Get("enabled"), field(saved, "enabled"), "true")}}
	if form.Get("time") == "" {
		return nil, usage("choose --time HH:MM and optionally --timezone ZONE (default UTC)")
	}
	if c.flags.Has("date") || saved["kind"] == "once" && !c.flags.Has("days") {
		form.Set("kind", "once")
		form.Set("date", cmp.Or(c.flags.Get("date"), field(saved, "date")))
	} else {
		form.Set("kind", "recurring")
		days := stringList(saved["days"])
		if c.flags.Has("days") {
			days = strings.Split(c.flags.Get("days"), ",")
		}
		if len(days) == 0 {
			days = []string{"0", "1", "2", "3", "4", "5", "6"}
		}
		for _, day := range days {
			day = strings.ToLower(strings.TrimSpace(day))
			for d := time.Sunday; d <= time.Saturday; d++ {
				if day == strings.ToLower(d.String()[:3]) || day == strings.ToLower(d.String()) {
					day = strconv.Itoa(int(d))
					break
				}
			}
			form.Add("days", day)
		}
	}
	before := action == "update"
	if saved["action"] == action {
		before = saved["createBackup"] == true
	}
	if c.flags.Has("backup") || c.flags.Has("skip-backup") {
		before = c.flags.Has("backup")
	}
	if before {
		form.Set("createBackup", "true")
		form.Set("updateBackup", "true")
	}
	if action == "command" {
		form.Set("command", cmp.Or(c.flags.Get("command"), field(saved, "command")))
	} else if c.flags.Has("command") {
		return nil, usage("--command requires the command action")
	}
	if action == "command" || action == "start" {
		if c.flags.Has("wait-empty") || c.flags.Has("announce") || c.flags.Has("then") {
			return nil, usage("this action cannot wait for players or warn them")
		}
		return form, nil
	}
	announce, _ := saved["announcements"].(object)
	leads := cmp.Or(c.flags.Get("announce"), strings.Join(stringList(announce["leadMinutes"]), ","))
	if leads != "" && leads != "off" {
		form.Set("announce", "true")
		form.Set("leadMinutes", leads)
	}
	wait, _ := saved["waitForEmpty"].(object)
	minutes := cmp.Or(c.flags.Get("wait-empty"), field(wait, "minutes"))
	if minutes != "" && minutes != "off" {
		form.Set("waitForEmpty", "true")
		form.Set("waitMinutes", minutes)
		form.Set("waitThen", cmp.Or(c.flags.Get("then"), field(wait, "then"), "skip"))
	} else if c.flags.Has("then") {
		return nil, usage("--then requires --wait-empty MINUTES")
	}
	return form, nil
}
