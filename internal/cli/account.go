package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/Crunging/Ludock/internal/api"
)

func (c *command) newPassword() (string, error) {
	password, err := c.secret("password-stdin", "New password")
	if err != nil || c.flags.Has("password-stdin") {
		return password, err
	}
	again, err := c.secret("password-stdin", "Repeat password")
	if err == nil && password != again {
		err = errors.New("passwords do not match")
	}
	return password, err
}

func (c *command) confirm(message string) error {
	if c.flags.Has("yes") {
		return nil
	}
	if !terminal(os.Stdin) {
		return usage(message + " Use --yes to confirm.")
	}
	fmt.Fprint(os.Stderr, clean(message), " [y/N] ")
	line, err := c.line()
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "yes", "y":
		return nil
	}
	return errors.New("cancelled")
}

// confirmName takes the name a list showed or the saved name, and returns the
// saved one, which Ludock checks. Lists add the container's name to servers
// that share a name.
func (c *command) confirmName(shown, saved string) (string, error) {
	typed := c.flags.Get("confirm")
	if typed == "" {
		if !terminal(os.Stdin) {
			return "", usage("confirm the server name with --confirm NAME")
		}
		fmt.Fprintf(os.Stderr, "Type %q to confirm: ", shown)
		line, err := c.line()
		if err != nil {
			return "", err
		}
		typed = line
	}
	if typed != shown && typed != saved {
		return "", errors.New("server name does not match")
	}
	return saved, nil
}

func (c *command) health() (object, error) { return c.get("/health", nil) }

func (c *command) signIn() (object, error) {
	fields := url.Values{}
	if c.name == "join" {
		link, err := c.secret("link-stdin", "Invite or reset link")
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(strings.TrimSpace(link))
		if err != nil || u.Scheme+"://"+u.Host != c.Origin || !strings.HasPrefix(u.Path, "/link/") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, usage("the link must match the Ludock address selected with --url")
		}
		fields.Set("token", strings.TrimPrefix(u.Path, "/link/"))
	} else {
		fields.Set("username", c.args[0])
	}
	path := "/" + c.name
	if c.name == "login" {
		password, err := c.secret("password-stdin", "Password")
		if err != nil {
			return nil, err
		}
		fields.Set("password", password)
	} else {
		if c.name == "join" {
			path = "/link"
		} else {
			status, err := c.get("/setup", nil)
			if err != nil {
				return nil, err
			}
			if status["setupRequired"] != true {
				return nil, errors.New("setup is complete, use ludock login USER")
			}
			if status["codeNeeded"] == true || c.flags.Has("setup-code-stdin") {
				code, err := c.secret("setup-code-stdin", "Setup code")
				if err != nil {
					return nil, err
				}
				fields.Set("bootstrapCode", code)
			}
		}
		password, err := c.newPassword()
		if err != nil {
			return nil, err
		}
		fields.Set("password", password)
		fields.Set("confirmation", password)
	}
	result, err := c.post(path, fields)
	if err != nil || result["twoFactorRequired"] != true {
		return result, err
	}
	code, err := c.secret("code-stdin", "Authenticator or recovery code")
	if err != nil {
		return nil, err
	}
	return c.post("/login/code", url.Values{"code": {code}})
}

func (c *command) account() (object, error) {
	switch c.name {
	case "logout":
		return c.post("/logout", nil)
	case "account show":
		return c.get("/account", nil)
	case "account revoke":
		if err := c.confirm("Sign out this session?"); err != nil {
			return nil, err
		}
		return c.post("/account/sessions/"+api.Segment(c.args[0])+"/revoke", nil)
	case "account enroll":
		return c.post("/account/two-factor/setup", nil)
	case "account cancel-enrollment":
		return c.post("/account/two-factor/cancel", nil)
	}
	password, err := c.secret("current-stdin", "Current password")
	if err != nil {
		return nil, err
	}
	form := url.Values{"currentPassword": {password}}
	switch c.name {
	case "account password":
		next, err := c.newPassword()
		if err != nil {
			return nil, err
		}
		form.Set("newPassword", next)
		form.Set("confirmPassword", next)
		return c.post("/account/password", form)
	case "account enable-2fa":
		code, err := c.secret("code-stdin", "Authenticator code")
		if err != nil {
			return nil, err
		}
		form.Set("code", code)
		return c.post("/account/two-factor/enable", form)
	default:
		return c.post("/account/two-factor/disable", form)
	}
}
