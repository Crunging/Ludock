package cli

import (
	"cmp"
	"fmt"
	"net/url"
	"strings"

	"github.com/Crunging/Ludock/internal/api"
)

func (c *command) users() (object, error) {
	switch c.name {
	case "users list":
		return c.get("/users", nil)
	case "users invite", "users create":
		role := cmp.Or(c.flags.Get("role"), "member")
		form := url.Values{"username": {c.args[0]}, "role": {role}}
		if role == "admin" {
			if err := c.confirm("Give " + c.args[0] + " administrator access to every server and setting?"); err != nil {
				return nil, err
			}
		}
		if c.name == "users create" {
			password, err := c.newPassword()
			if err != nil {
				return nil, err
			}
			form.Set("access", "password")
			form.Set("password", password)
		}
		return c.post("/users", form)
	}
	list, err := c.get("/users", nil)
	if err != nil {
		return nil, err
	}
	user, err := find(items(list), c.args[0], "username")
	if err != nil {
		return nil, err
	}
	if c.name == "users show" {
		return user, nil
	}
	action := strings.TrimPrefix(c.name, "users ")
	base := "/users/" + api.Segment(field(user, "id"))
	form := c.fields("role", "disabled")
	if c.name == "users access" {
		if len(form) == 0 {
			return nil, usage("choose --role or --disabled")
		}
		if !form.Has("role") {
			form.Set("role", field(user, "role"))
		}
	}
	prompt := map[string]string{"access": "Change access for", "link": "Issue a one-time sign-in link for", "revoke-link": "Revoke the link for", "reset-password": "Reset the password for", "reset-2fa": "Turn off two-factor sign-in for", "delete": "Delete the account for"}
	if err := c.confirm(prompt[action] + " " + field(user, "username") + "?"); err != nil {
		return nil, err
	}
	switch action {
	case "reset-password":
		password, err := c.newPassword()
		if err != nil {
			return nil, err
		}
		form.Set("password", password)
	case "reset-2fa":
		action = "reset-two-factor"
	case "revoke-link":
		action = "link/revoke"
	}
	return c.post(base+"/"+action, form)
}

func stringList(raw any) []string {
	values, _ := raw.([]any)
	list := make([]string, 0, len(values))
	for _, v := range values {
		list = append(list, fmt.Sprint(v))
	}
	return list
}

func hostWarning(status object) string {
	if status["controlsHost"] == true {
		return "This server can control the host. Give more than view access only to people you trust with the host."
	}
	if status["hostAccessUnknown"] == true {
		return "Ludock could not check host access. Review this container in Docker before granting more than view access."
	}
	return ""
}

func (c *command) sharing() (object, error) {
	server, err := c.server(c.args[0])
	if err != nil {
		return nil, err
	}
	base := serverPath(server) + "/sharing"
	list, err := c.get(base, nil)
	if err != nil || c.name == "sharing list" {
		return list, err
	}
	name := c.args[1]
	level := c.flags.Get("level")
	if c.flags.Has("capability") {
		if level != "" && level != "custom" {
			return nil, usage("choose a level or a custom list of capabilities")
		}
		level = "custom"
	}
	form := c.fields("capability")
	form.Set("bindingRevision", field(list, "bindingRevision"))
	if c.name == "sharing invite" {
		form.Set("person", "new")
		form.Set("username", name)
	} else {
		available := items(object{"items": list["available"]})
		match, err := find(append(items(list), available...), name, "username")
		if err != nil {
			return nil, err
		}
		name = field(match, "username")
		if match["level"] != nil {
			base += "/" + api.Segment(field(match, "id"))
			form["previous"] = stringList(match["capabilities"])
		} else if c.name == "sharing remove" {
			return nil, fmt.Errorf("this server is not shared with %s", name)
		} else {
			form.Set("person", field(match, "id"))
		}
	}
	if c.name == "sharing remove" {
		level = "none"
	} else if level == "" || level == "none" {
		return nil, usage("choose --level see, start, run or full, or supply --capability")
	}
	form.Set("level", level)
	message := fmt.Sprintf("Give %s %s access to %s?", name, level, server["name"])
	if level == "none" {
		message = fmt.Sprintf("Stop sharing %s with %s?", server["name"], name)
	}
	if warning := hostWarning(list); warning != "" && level != "none" {
		message = warning + "\n" + message
	}
	if err := c.confirm(message); err != nil {
		return nil, err
	}
	return c.post(base, form)
}
