// Package cli runs the command-line client. The running Ludock service owns
// discovery, permissions, locks, and jobs, also when the client runs locally.
package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/auth"
)

type session struct {
	Origin string `json:"origin"`
	Cookie string `json:"cookie"`
	CSRF   string `json:"csrf"`
}

type client struct {
	session
	file      string
	challenge string
	http      *http.Client
}

func newClient(address, file string) (*client, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, usage("give --url an HTTP or HTTPS address such as http://localhost:3000")
	}
	origin := u.Scheme + "://" + u.Host
	if file == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return nil, errors.New("choose a session file with --session")
		}
		file = filepath.Join(dir, "ludock", fmt.Sprintf("%x.json", sha256.Sum256([]byte(origin))))
	}
	// Never send a request body, a cookie or a CSRF header to a redirect.
	c := &client{session: session{Origin: origin}, file: file, http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return c, nil
}

func (c *client) load() error {
	info, err := os.Lstat(c.file)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("sign in with ludock login USER first")
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return errors.New("use a private session file readable only by you (mode 0600)")
	}
	data, err := os.ReadFile(c.file)
	var saved session
	if err != nil || json.Unmarshal(data, &saved) != nil || saved.Cookie == "" || saved.CSRF == "" {
		return errors.New("cannot read session, sign in again")
	}
	if saved.Origin != c.Origin {
		return errors.New("session belongs to a different Ludock address")
	}
	c.session = saved
	return nil
}

// Save a rotation atomically. A partial session must never replace a usable one.
func (c *client) save() error {
	dir := filepath.Dir(c.file)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(c.session)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), c.file)
}

func (c *client) headers() http.Header {
	h := make(http.Header)
	h.Set("Accept", "application/json")
	h.Set("User-Agent", "Ludock CLI")
	h.Set("Origin", c.Origin)
	if c.Cookie != "" {
		h.Set("Cookie", (&http.Cookie{Name: auth.SessionCookie, Value: c.Cookie}).String())
		h.Set(api.CSRFHeader, c.CSRF)
	}
	if c.challenge != "" {
		h.Set("Cookie", (&http.Cookie{Name: auth.ChallengeCookie, Value: c.challenge}).String())
	}
	return h
}

func (c *client) do(ctx context.Context, method, path, contentType string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Origin+api.Prefix+path, body)
	if err != nil {
		return nil, errors.New("invalid request address")
	}
	req.Header = c.headers()
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if body != nil {
		req.ContentLength = size
	}
	response, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// An HTTP error can include the full URL, including private filenames.
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return nil, fmt.Errorf("cannot reach Ludock at %s: %w", c.Origin, err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		defer response.Body.Close()
		return nil, readFailure(response)
	}
	for _, cookie := range response.Cookies() {
		switch cookie.Name {
		case auth.ChallengeCookie:
			c.challenge = cookie.Value
		case auth.SessionCookie:
			c.Cookie, c.CSRF = cookie.Value, response.Header.Get(api.CSRFHeader)
			if cookie.MaxAge < 0 {
				err = os.Remove(c.file)
				if errors.Is(err, os.ErrNotExist) {
					err = nil
				}
			} else if c.Cookie == "" || c.CSRF == "" {
				err = errors.New("missing session information")
			} else {
				err = c.save()
			}
			if err != nil {
				response.Body.Close()
				return nil, fmt.Errorf("could not update the local session file: %w", err)
			}
		}
	}
	return response, nil
}

type failure api.Problem

func (e *failure) Error() string { return e.Message }

func readFailure(response *http.Response) error {
	var f api.Failure
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&f); err == nil && f.Error.Message != "" {
		return (*failure)(&f.Error)
	}
	return &failure{Code: "HTTP_ERROR", Message: fmt.Sprintf("Ludock returned HTTP %d (%s)", response.StatusCode, http.StatusText(response.StatusCode))}
}

type object = map[string]any

func decodeResponse(response *http.Response) (object, error) {
	defer response.Body.Close()
	decoder := json.NewDecoder(response.Body)
	decoder.UseNumber()
	var result object
	if err := decoder.Decode(&result); err != nil || result == nil {
		return nil, errors.New("expected a JSON reply from Ludock, check the server address and version")
	}
	return result, nil
}

type command struct {
	*client
	ctx   context.Context
	name  string
	args  []string
	flags url.Values
	json  bool
	in    *bufio.Reader
}

func (c *command) request(method, path string, values url.Values) (object, error) {
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Minute)
	defer cancel()
	var body io.Reader
	var kind string
	var size int64
	if method == "GET" {
		if len(values) > 0 {
			path += "?" + values.Encode()
		}
	} else {
		content := values.Encode()
		body, kind, size = strings.NewReader(content), "application/x-www-form-urlencoded", int64(len(content))
	}
	resp, err := c.do(ctx, method, path, kind, body, size)
	if err != nil {
		return nil, err
	}
	return decodeResponse(resp)
}

func (c *command) get(path string, values url.Values) (object, error) {
	return c.request("GET", path, values)
}

func (c *command) post(path string, values url.Values) (object, error) {
	return c.request("POST", path, values)
}

func field(m object, key string) string {
	if v := m[key]; v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func items(m object) []object {
	raw, _ := m["items"].([]any)
	result := make([]object, 0, len(raw))
	for _, item := range raw {
		if row, ok := item.(object); ok {
			result = append(result, row)
		}
	}
	return result
}

func find(rows []object, query, key string) (object, error) {
	if query == "" {
		return nil, usage("an ID or name is required")
	}
	var matches []object
	for _, row := range rows {
		if field(row, "id") == query {
			return row, nil
		}
		if key != "" && strings.EqualFold(field(row, key), query) {
			matches = append(matches, row)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return nil, fmt.Errorf("no matching entry for %q", query)
	default:
		return nil, fmt.Errorf("more than one match for %q, use its ID", query)
	}
}
