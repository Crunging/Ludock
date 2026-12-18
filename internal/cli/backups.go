package cli

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/Crunging/Ludock/internal/api"
)

func (c *command) backups() (object, error) {
	server, err := c.server(c.args[0])
	if err != nil {
		return nil, err
	}
	base := serverPath(server) + "/backups"
	switch c.name {
	case "backups list":
		return c.get(base, nil)
	case "backups preflight":
		return c.get(base+"/preflight", c.fields("again"))
	}
	id := c.args[1]
	path := "/backups/" + api.Segment(id)
	archive := serverPath(server) + path
	query := c.fields("root", "path", "limit")
	if c.flags.Has("copy") {
		query.Set("copy", "1")
	}
	switch c.name {
	case "backups browse":
		if c.flags.Has("search") {
			query.Set("q", c.flags.Get("search"))
		}
		return c.get(archive+"/folder", query)
	case "backups download":
		suffix := "/download"
		if query.Has("root") || query.Has("path") {
			if query.Get("root") == "" || query.Get("path") == "" {
				return nil, usage("use both --root and --path to download an item")
			}
			suffix = "/file"
		}
		return c.download(archive+suffix, query, c.args[2])
	case "backups keep":
		return c.post(archive+"/keep", c.fields("note"))
	case "backups release", "backups retry-copy":
		retry := c.name == "backups retry-copy"
		flag := "kept-at"
		if retry {
			flag = "retry-at"
		}
		at := c.flags.Get(flag)
		if at == "" {
			list, err := c.get(base, nil)
			if err != nil {
				return nil, err
			}
			row, err := find(items(list), id, "")
			if err != nil {
				return nil, err
			}
			at = field(row, camel(flag))
		}
		if at == "" || at == "0" {
			return nil, errors.New("backup is not awaiting this action")
		}
		if retry {
			return c.post(archive+"/retry-copy", url.Values{"retryAt": {at}})
		}
		if err := c.confirm("Allow automatic removal of backup " + id + "?"); err != nil {
			return nil, err
		}
		return c.post(archive+"/release", url.Values{"keptAt": {at}})
	case "backups delete":
		target := archive + "/delete"
		if c.flags.Has("forget") {
			target += "?folderAway=1"
		}
		if err := c.confirm("Delete backup " + id + " and its copies on " + field(server, "name") + "?"); err != nil {
			return nil, err
		}
		return c.post(target, nil)
	}
	return nil, usage("unknown backup command")
}

// Never replace an existing file. A failed or interrupted stream must not
// leave a plausible-looking archive at the chosen path.
func (c *command) download(path string, query url.Values, dest string) (object, error) {
	if dest == "-" && (c.json || terminal(os.Stdout)) {
		return nil, usage("redirect binary output or choose a file, without --json for stdout")
	}
	resp, err := c.do(c.ctx, "GET", path+"?"+query.Encode(), "", nil, 0)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		return nil, errors.New("expected a file download")
	}
	if dest == "-" {
		_, err = io.Copy(os.Stdout, resp.Body)
		return nil, err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(f, resp.Body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		if removeErr := os.Remove(dest); removeErr != nil {
			return nil, fmt.Errorf("download failed and a partial file remains: %w", err)
		}
		return nil, err
	}
	return object{"file": dest, "bytes": n}, nil
}
