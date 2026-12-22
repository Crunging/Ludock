package cli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestSessionStaysAtItsOrigin(t *testing.T) {
	t.Parallel()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed redirect with a private request") }))
	defer other.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	file := filepath.Join(t.TempDir(), "private", "session.json")
	owner, err := newClient(source.URL, file)
	if err != nil {
		t.Fatal(err)
	}
	owner.Cookie, owner.CSRF = "first", "csrf"
	if err = owner.save(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("session is not private")
	}
	if err = owner.load(); err != nil {
		t.Fatal(err)
	}
	c := command{client: owner, ctx: t.Context()}
	if _, err = c.post("/account/password", url.Values{"newPassword": {"private"}}); err == nil {
		t.Fatal("accepted redirect")
	}
	wrong, err := newClient(other.URL, file)
	if err != nil {
		t.Fatal(err)
	}
	if wrong.load() == nil {
		t.Fatal("accepted a session for another origin")
	}
	if err = os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if owner.load() == nil {
		t.Fatal("accepted a session readable by other users")
	}
}

func TestDownloadLeavesNoPartialArchive(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", "attachment")
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("cut short"))
	}))
	defer server.Close()
	cli, err := newClient(server.URL, filepath.Join(t.TempDir(), "session"))
	if err != nil {
		t.Fatal(err)
	}
	c := command{client: cli, ctx: t.Context()}
	dest := filepath.Join(t.TempDir(), "game.tar")
	if _, err := c.download("/backup", nil, dest); err == nil {
		t.Fatal("accepted a truncated archive")
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial file left behind", err)
	}
	if err := os.WriteFile(dest, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.download("/backup", nil, dest); err == nil {
		t.Fatal("replaced an existing archive")
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "original" {
		t.Fatal("existing file changed", err)
	}
}

func TestUploadKeepsFileNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"caf\u00e9.cfg", "caf\xe9.cfg"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if sources, err := gather([]string{filepath.Join(dir, "caf\u00e9.cfg")}, false); err != nil || sources[0].Name != "caf\u00e9.cfg" {
		t.Fatal(sources, err)
	}
	if sources, err := gather([]string{dir}, false); err == nil {
		t.Fatal("a file would be stored under another name", sources)
	}
}

func TestCancelDuringSignIn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &command{ctx: ctx, in: bufio.NewReader(reader), flags: url.Values{"password-stdin": {"true"}}}
		done := make(chan error, 1)
		go func() {
			_, err := c.secret("password-stdin", "Password")
			done <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		default:
			t.Fatal("still waiting for the password after cancellation")
		}
	})
}

func TestTimeoutWhileWaitingNamesTheOperation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		_, err := (&command{ctx: ctx, json: true}).wait(object{"id": "backup-1", "status": "running"})
		if got := stopReason(err, "timed out"); got != "timed out; operation backup-1 keeps running in Ludock" || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(got, err)
		}
	})
}

func TestOptionsAreSpecificToTheCommand(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"servers", "restart", "oak", "--yes=false"},
		{"servers", "stop", "oak", "--backup"},
		{"servers", "start", "oak", "--key", "--wait"},
		{"servers", "monitor", "oak", "--enabled", "maybe"},
		{"schedules", "create", "oak", "start", "--days", "mon", "--days", "sun"},
		{"servers", "resources", "oak", "--range", "week"},
		{"files", "list", "oak", "--limit=0"},
		{"files", "delete", "oak"},
	} {
		if _, _, err := parse(args); err == nil {
			t.Fatal("accepted", args)
		}
	}
	_, c, err := parse([]string{"--yes", "files", "delete", "oak", "--", "--json", "--replace"})
	if err != nil || c.json || len(c.args) != 3 || c.args[1] != "--json" {
		t.Fatal("a filename changed the options", err)
	}
}
