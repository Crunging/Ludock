package cli

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/api"
)

func (c *command) settings() (object, error) {
	switch c.name {
	case "settings show":
		return c.get("/settings", nil)
	case "settings storage":
		return c.get("/settings/backup-storage", nil)
	case "settings retry":
		return c.post("/settings/backups/retry", nil)
	case "settings connection":
		return c.post("/settings/connection", url.Values{"host": {c.args[0]}})
	case "settings image-checks", "settings logging":
		if c.args[0] != "true" && c.args[0] != "false" {
			return nil, usage("expected true or false")
		}
		if c.name == "settings logging" {
			return c.post("/settings/logging", url.Values{"verbose": {c.args[0]}})
		}
		return c.post("/settings/image-updates", url.Values{"enabled": {c.args[0]}})
	case "settings upload-limit":
		return c.post("/settings/upload-limit", url.Values{"limit": {c.args[0]}})
	case "settings proxies":
		if c.flags.Has("trust-current") == c.flags.Has("trusted") {
			return nil, usage("specify either --trusted or --trust-current")
		}
		values := c.fields("trusted")
		if c.flags.Has("trust-current") {
			current, err := c.get("/settings", nil)
			if err != nil {
				return nil, err
			}
			proxies, _ := current["proxies"].(object)
			peer := field(proxies, "forwarded")
			if peer == "" {
				return nil, errors.New("no untrusted reverse proxy was detected")
			}
			values.Set("trust", peer)
		}
		if err := c.confirm(fmt.Sprintf("Replace trusted proxies with %q?", cmp.Or(values.Get("trusted"), values.Get("trust")))); err != nil {
			return nil, err
		}
		return c.post("/settings/proxies", values)
	case "settings backups":
		current, err := c.get("/settings", nil)
		if err != nil {
			return nil, err
		}
		saved, ok := current["backups"].(object)
		if !ok || field(saved, "problem") != "" {
			return nil, errors.New("could not read current backup settings")
		}
		values := c.fields("destination", "copy-to")
		if !c.flags.Has("max-gib") && !c.flags.Has("reserve-gib") && len(values) == 0 {
			return nil, usage("specify a folder or a space limit")
		}
		for option, key := range map[string]string{"max-gib": "maxGiB", "reserve-gib": "reserveGiB", "destination": "destination"} {
			values.Set(key, field(saved, key))
			if c.flags.Has(option) {
				values.Set(key, c.flags.Get(option))
			}
		}
		if err := c.confirm("Apply the new folders and retention limits? Automatic cleanup may remove older backups."); err != nil {
			return nil, err
		}
		return c.post("/settings/backups", values)
	case "system games":
		return c.get("/settings/system/games", nil)
	case "system show":
		return c.get("/settings/system", nil)
	case "system update-status":
		return c.get("/settings/ludock-update", nil)
	case "system check-update":
		return c.post("/settings/ludock-check", nil)
	case "system dismiss":
		return c.post("/settings/ludock-update/dismiss", url.Values{"id": {c.args[0]}})
	default:
		if err := c.confirm("Update Ludock now? The service will restart."); err != nil {
			return nil, err
		}
		return c.post("/settings/ludock-update", nil)
	}
}

func (c *command) checklist() (object, error) {
	switch c.name {
	case "attention":
		return c.get("/attention", nil)
	case "checklist dismiss":
		return c.post("/checklist/"+api.Segment(c.args[0])+"/dismiss", nil)
	case "checklist restore":
		return c.post("/checklist/restore", nil)
	}
	timezone := cmp.Or(c.flags.Get("timezone"), "UTC")
	form := url.Values{"timezone": {timezone}}
	result, err := c.get("/checklist", form)
	if err != nil || c.name == "checklist list" {
		return result, err
	}
	key := strings.TrimPrefix(c.name, "checklist ")
	var choices []object
	for _, row := range items(result) {
		if row["key"] == key {
			choices = items(object{"items": row["options"]})
		}
	}
	var plans []string
	for _, arg := range c.args {
		selected, err := find(choices, arg, "name")
		if err != nil {
			return nil, fmt.Errorf("setup suggestions: %w", err)
		}
		value := field(selected, "confirmation")
		if slices.Contains(form["server"], value) {
			return nil, usage("select each server once")
		}
		form.Add("server", value)
		plans = append(plans, strings.TrimSpace(field(selected, "name")+" "+field(selected, "plan")))
	}
	action := "Enable automatic restart"
	if key == "backups" {
		action = "Schedule nightly backups (" + timezone + ")"
	}
	if err := c.confirm(action + " for " + strings.Join(plans, ", ") + "?"); err != nil {
		return nil, err
	}
	return c.post("/checklist/"+key, form)
}

func (c *command) notifications() (object, error) {
	switch c.name {
	case "notifications deliveries":
		return c.get("/settings/deliveries", nil)
	case "notifications retry":
		return c.post("/settings/notifications/deliveries/"+api.Segment(c.args[0])+"/retry", nil)
	}
	if c.name == "notifications test" || c.name == "notifications result" {
		base := "/settings/notifications/" + api.Segment(c.args[0])
		if c.name == "notifications result" {
			return c.get(base+"/tests/"+api.Segment(c.args[1]), nil)
		}
		d, err := c.post(base+"/test", nil)
		if err != nil || !c.flags.Has("wait") {
			return d, err
		}
		for d["state"] == "queued" && d["paused"] != true {
			select {
			case <-c.ctx.Done():
				return d, c.ctx.Err()
			case <-time.After(time.Second):
			}
			d, err = c.get(base+"/tests/"+api.Segment(field(d, "id")), nil)
			if err != nil {
				return nil, err
			}
		}
		if d["state"] != "delivered" {
			return d, errors.New("the test notification was not delivered")
		}
		return d, nil
	}
	result, err := c.get("/settings", nil)
	if err != nil {
		return nil, err
	}
	list := object{"items": result["notifications"]}
	if c.name == "notifications list" {
		return list, nil
	}
	current, err := find(items(list), c.args[0], "destination")
	if err != nil || c.name == "notifications show" {
		return current, err
	}
	return c.configureNotification(current)
}

func (c *command) configureNotification(current object) (object, error) {
	dest := field(current, "destination")
	allowed := []string{"enabled", "alert"}
	switch dest {
	case "discord":
		allowed = append(allowed, "url-stdin")
	case "ntfy":
		allowed = append(allowed, "url-stdin", "topic-stdin", "token-stdin", "clear-token")
	case "gotify":
		allowed = append(allowed, "url-stdin", "token-stdin")
	case "webhook":
		allowed = append(allowed, "url-stdin", "token-stdin", "clear-token")
	case "telegram":
		allowed = append(allowed, "token-stdin", "chat-id")
	case "email":
		allowed = append(allowed, "host", "port", "security", "username", "password-stdin", "sender", "recipients")
	}
	global := options(globalOptions)
	for k := range c.flags {
		if _, ok := global[k]; !ok && k != "yes" && !slices.Contains(allowed, k) {
			return nil, usage("--" + k + " does not apply to " + dest)
		}
	}
	form := url.Values{}
	changed := false
	for _, flag := range allowed {
		if c.flags.Has(flag) {
			changed = true
		}
		if strings.HasSuffix(flag, "-stdin") || flag == "alert" || flag == "clear-token" {
			continue
		}
		key := camel(flag)
		if c.flags.Has(flag) {
			form.Set(key, c.flags.Get(flag))
		} else if s := field(current, key); s != "" && !(key == "port" && s == "0") {
			form.Set(key, s)
		}
	}
	if !changed {
		return nil, usage("choose a setting to change")
	}
	if c.flags.Has("clear-token") && c.flags.Has("token-stdin") {
		return nil, usage("do not set and clear a token together")
	}
	if c.flags.Has("clear-token") {
		form.Set("clearToken", "true")
	}
	alerts := stringList(current["alerts"])
	if c.flags.Has("alert") {
		alerts = c.flags["alert"]
	}
	for _, a := range alerts {
		if !slices.Contains([]string{"problems", "failures", "results", "images", "players"}, a) {
			return nil, usage("choose problems, failures, results, images or players for --alert")
		}
		form.Add("alerts", a)
	}
	for _, key := range []string{"url", "topic", "token", "password"} {
		if flag := key + "-stdin"; c.flags.Has(flag) {
			secret, err := c.secret(flag, key)
			if err != nil {
				return nil, err
			}
			if secret == "" {
				return nil, usage("empty " + key)
			}
			form.Set(key, secret)
		}
	}
	if err := c.confirm("Save settings for " + field(current, "label") + "?"); err != nil {
		return nil, err
	}
	return c.post("/settings/notifications/"+api.Segment(dest), form)
}
