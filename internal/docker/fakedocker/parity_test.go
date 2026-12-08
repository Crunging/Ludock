package fakedocker_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/docker/fakedocker"
)

const golden = "testdata/docker.trace"
const runLabel = "ludock.parity"
const idle = "trap 'exit 0' TERM; echo ready; while :; do sleep 60 & wait; done"
const alpinePath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

type scenario struct {
	name string
	run  func(*parity)
}

type parity struct {
	suite             *testing.T
	t                 *testing.T
	ctx               context.Context
	c                 *docker.Client
	fake              *fakedocker.Engine
	suffix, base, api string
	ids               map[string]string
	runs              map[string]int
	legacyID          *bool
	trace             *strings.Builder
}

// The same client conversations run against the fake and, on disposable CI runners, Docker.
func TestMatchesRealDocker(t *testing.T) {
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile("../../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	pin := regexp.MustCompile(`(?m)^ARG ALPINE_IMAGE=(alpine):[^@\n]+(@sha256:[a-f0-9]{64})$`).FindStringSubmatch(string(file))
	if pin == nil {
		t.Fatal("missing Alpine pin")
	}
	for _, side := range []string{"fake", "real"} {
		t.Run(side, func(t *testing.T) {
			p := parity{suite: t, t: t, suffix: strings.ToLower(rand.Text()), base: pin[1] + pin[2]}
			if side == "real" {
				if os.Getenv("LUDOCK_DOCKER_E2E") != "disposable-daemon" {
					t.Skip("requires a disposable Docker daemon")
				}
				socket := os.Getenv("LUDOCK_DOCKER_SOCKET")
				if socket == "" {
					socket = "/var/run/docker.sock"
				}
				p.c = docker.New(socket)
			} else {
				e, err := fakedocker.Start(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { e.Close() })
				p.fake, p.c = e, docker.New(e.Socket)
				e.OnStart = func(c *fakedocker.Container) {
					if strings.Contains(strings.Join(c.CreateRequest.Cmd, " "), "echo ready;") {
						e.Update(c.ID, func(c *fakedocker.Container) { c.Logs = append(c.Logs, "ready") })
					}
				}
				id := "sha256:" + strings.Repeat("1", 64)
				e.PublishImage(p.base, id)
				e.SetImageConfig(id, map[string]any{"Cmd": []string{"/bin/sh"}, "Env": []string{alpinePath}})
			}
			var trace strings.Builder
			var legacyID bool
			p.legacyID = &legacyID
			p.trace = &trace
			p.ctx = t.Context()
			// Even a failed prerequisite leaves a diagnostic and the other independent scenarios in the artifact.
			defer func() {
				got := trace.String()
				if side == "real" {
					out := os.Getenv("LUDOCK_DOCKER_TRACE")
					if out == "" {
						out = filepath.Join(os.TempDir(), "ludock-docker-real-"+p.suffix+".trace")
					}
					if err := os.WriteFile(out, []byte(got), 0600); err != nil {
						t.Error(err)
					}
					if got != string(want) || t.Failed() {
						t.Logf("real trace at %s\n%s", out, got)
					}
				}
				if got != string(want) {
					diff := exec.Command("diff", "-u", golden, "-")
					diff.Stdin = strings.NewReader(got)
					if patch, _ := diff.Output(); len(patch) > 0 {
						t.Errorf("trace differs:\n%s", patch)
					} else {
						t.Errorf("trace differs from %s:\n%s", golden, got)
					}
				}
			}()
			feed, cancelFeed := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancelFeed()
			stream, err := docker.New(p.c.Socket()).Events(feed, docker.Filters{"type": {"container"}})
			p.must(err)
			defer stream.Close()
			events := make(chan event, 256)
			go func() {
				defer close(events)
				dec := json.NewDecoder(stream)
				for {
					var e event
					if err := dec.Decode(&e); err != nil {
						return
					}
					select {
					case events <- e:
					case <-feed.Done():
						return
					}
				}
			}()
			for _, sc := range []scenario{
				{"engine and images", images},
				{"image defaults", defaults},
				{"container lifecycle", lifecycle},
				{"helper containers", helpers},
				{"volumes", volumes},
				{"stop signal", signals},
				{"exit without restart", func(p *parity) { p.crash("no") }},
				{"exit under always", func(p *parity) { p.crash("always") }},
				{"exit under unless-stopped", func(p *parity) { p.crash("unless-stopped") }},
				{"exit under on-failure", func(p *parity) { p.crash("on-failure") }},
				{"health", health},
				{"logs and attach", func(p *parity) { p.logs(false) }},
				{"TTY logs and attach", func(p *parity) { p.logs(true) }},
				{"exec", execs},
				{"archive and stats", archiveStats},
			} {
				t.Run(sc.name, func(t *testing.T) {
					q := p
					q.t = t
					q.ids = map[string]string{}
					q.runs = map[string]int{}
					limit := 25 * time.Second
					if sc.name == "engine and images" {
						limit = time.Minute
					}
					ctx, cancel := context.WithTimeout(feed, limit)
					defer cancel()
					q.ctx = ctx
					if trace.Len() > 0 {
						q.line("")
					}
					q.line("[%s]", sc.name)
					defer func() {
						if t.Failed() {
							q.line("INCOMPLETE (see test failure)")
						}
					}()

					sc.run(&q)
					p.api = q.api
					q.events(events)
				})
			}
			p.line("\ncontainer events with legacy id: %t", legacyID)
		})
	}
}

func (p *parity) line(format string, args ...any) { fmt.Fprintf(p.trace, format+"\n", args...) }
func (p *parity) name(role string) string         { return "ludock-parity-" + p.suffix + "-" + role }
func (p *parity) must(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}
func outcome(err error) string {
	if err == nil {
		return "ok"
	}
	if n := docker.StatusCode(err); n != 0 {
		return fmt.Sprintf("HTTP %d", n)
	}
	return err.Error()
}

func cleanup(t *testing.T, fn func(context.Context) error) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := fn(ctx); err != nil && !docker.IsNotFound(err) {
			t.Errorf("cleanup: %v", err)
		}
	})
}

func (p *parity) own(role, id string, err error) string {
	p.t.Helper()
	if id != "" {
		cleanup(p.t, func(ctx context.Context) error { return p.c.Remove(ctx, id, true, true) })
		p.ids[id] = role
	}
	p.must(err)
	return id
}

func (p *parity) create(role string, fields map[string]any) string {
	p.t.Helper()
	if fields == nil {
		fields = map[string]any{}
	}
	if fields["Image"] == nil {
		fields["Image"] = p.base
	}
	if fields["Cmd"] == nil && fields["Image"] == p.base {
		fields["Cmd"] = []string{"sh", "-c", idle}
	}
	labels, _ := fields["Labels"].(map[string]string)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[runLabel] = p.suffix
	fields["Labels"] = labels
	name := p.name(role)
	if role == "unnamed" {
		name = ""
	}
	id, err := p.c.Create(p.ctx, name, "", fields)
	return p.own(role, id, err)
}

func (p *parity) inspect(id string) *docker.ContainerInspect {
	p.t.Helper()
	c, err := p.c.Inspect(p.ctx, id)
	p.must(err)
	return c
}

// Return the last observation too, so a missing transition remains visible in the recorded trace.
func until(ctx context.Context, limit time.Duration, observed func() bool) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		if observed() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}
func (p *parity) start(id string) { p.t.Helper(); p.must(p.c.Start(p.ctx, id)) }
func (p *parity) ready(id string) {
	p.t.Helper()
	p.runs[id]++
	if !until(p.ctx, 4*time.Second, func() bool {
		return bytes.Count(p.readLogs(id, docker.LogsOptions{Stdout: true, Tail: -1}), []byte("ready\n")) >= p.runs[id]
	}) {
		p.t.Fatal("process did not signal readiness")
	}
}
func (p *parity) programFiles(id string, files map[string]string) {
	if p.fake != nil {
		p.fake.Update(id, func(c *fakedocker.Container) { c.Files = files })
	}
}
func stamp(s string) string {
	if s == "" {
		return "absent"
	}
	ts, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return "invalid"
	}
	if ts.IsZero() {
		return "zero"
	}
	return "valid"
}
func count(n float64) string {
	if n > 0 {
		return ">0"
	}
	if n < 0 {
		return "<0"
	}
	return "0"
}
func (p *parity) state(label, id string) { p.showState(label, p.inspect(id)) }
func (p *parity) showState(label string, c *docker.ContainerInspect) {
	s := c.State
	created, _ := time.Parse(time.RFC3339Nano, c.Created)
	start, _ := time.Parse(time.RFC3339Nano, s.StartedAt)
	end, _ := time.Parse(time.RFC3339Nano, s.FinishedAt)
	ordered := !created.IsZero() && (start.IsZero() || !start.Before(created)) && (end.IsZero() || !end.Before(created))
	if !start.IsZero() && !end.IsZero() {
		if s.Running && !s.Restarting {
			ordered = ordered && !start.Before(end)
		} else {
			ordered = ordered && !end.Before(start)
		}
	}
	p.line("%s: %s running=%t restarting=%t paused=%t OOM=%t exit=%d restarts=%s created=%s start=%s finish=%s ordered=%t", label, s.Status, s.Running, s.Restarting, s.Paused, s.OOMKilled, s.ExitCode, count(float64(c.RestartCount)), stamp(c.Created), stamp(s.StartedAt), stamp(s.FinishedAt), ordered)
}

func (p *parity) delImage(t *testing.T, ref string) {
	if p.fake == nil {
		cleanup(t, func(ctx context.Context) error {
			res, err := p.c.Request(ctx, "DELETE", p.api+"/images/"+url.PathEscape(ref)+"?noprune=1", nil)
			if err == nil {
				res.Body.Close()
			}
			return err
		})
	}
}

func images(p *parity) {
	p.line("ping=%s negotiate=%s incompatible=%v", outcome(p.c.Ping(p.ctx)), outcome(p.c.Negotiate(p.ctx)), p.c.Incompatible())
	res, err := p.c.Request(p.ctx, "GET", "/version", nil)
	p.must(err)
	var v struct{ APIVersion string }
	p.must(json.NewDecoder(res.Body).Decode(&v))
	res.Body.Close()
	p.api = "/v" + v.APIVersion
	p.line("advertised API version valid=%t", regexp.MustCompile(`^1\.\d+$`).MatchString(v.APIVersion))
	// Each later scenario uses the pulled base. Cleanup belongs to the enclosing run.
	_, before := p.c.InspectImage(p.ctx, p.base)
	if before != nil && !docker.IsNotFound(before) {
		p.t.Fatal(before)
	}
	digest, err := p.c.PullDigest(p.ctx, p.base, "", "")
	p.line("pull=%s digest valid=%t matches pin=%t", outcome(err), sha.MatchString(digest), strings.HasSuffix(p.base, "@"+digest))
	p.must(err)
	if docker.IsNotFound(before) {
		p.delImage(p.suite, p.base)
	}
	img, err := p.c.InspectImageConfig(p.ctx, p.base)
	p.must(err)
	missingPull := "alpine:" + p.name("missing-pull")
	err = p.c.Pull(p.ctx, missingPull, "", "")
	if err == nil {
		p.delImage(p.t, missingPull)
	}
	p.line("pull missing tag: %s", outcome(err))
	tag := p.name("image") + ":tag"
	_, err = p.c.InspectImage(p.ctx, tag)
	if !docker.IsNotFound(err) {
		p.t.Fatalf("new image tag already used or unavailable: %v", err)
	}
	p.must(p.c.Tag(p.ctx, img.ID, tag))
	p.delImage(p.t, tag)
	for _, x := range []struct{ label, ref string }{{"tag", tag}, {"digest", p.base}, {"ID", img.ID}, {"missing", p.name("missing")}} {
		id, err := p.c.InspectImage(p.ctx, x.ref)
		p.line("inspect %s: %s same ID=%t", x.label, outcome(err), id == img.ID)
	}
	p.line("image: ID valid=%t OS=%q architecture matches runner=%t variant=%q cmd=%s env=%s", sha.MatchString(img.ID), img.OS, img.Architecture == runtime.GOARCH, img.Variant, img.Config["Cmd"], img.Config["Env"])
	p.line("repo digests: present=%t includes pin=%t", len(img.RepoDigests) > 0, slices.ContainsFunc(img.RepoDigests, func(ref string) bool { return strings.HasSuffix(ref, "@"+strings.Split(p.base, "@")[1]) }))
	valid, runnerReady, otherUnavailable := true, false, false
	for _, m := range img.Manifests {
		if m.Kind == "attestation" {
			continue
		}
		if m.Kind != "image" || !sha.MatchString(m.ID) || m.ImageData == nil || m.ImageData.Platform.OS == "" || m.ImageData.Platform.Architecture == "" {
			valid = false
			continue
		}
		platform := m.ImageData.Platform
		runner := platform.OS == "linux" && platform.Architecture == runtime.GOARCH
		runnerReady = runnerReady || runner && m.Available
		otherUnavailable = otherUnavailable || !runner && !m.Available
	}
	p.line("image manifests: valid digests and platforms=%t runner available=%t another platform unavailable=%t", valid, runnerReady, otherUnavailable)
	variant, err := p.c.InspectImageVariant(p.ctx, p.base, docker.Platform{OS: "linux", Architecture: runtime.GOARCH})
	p.line("inspect runner variant: %s ID valid=%t cmd=%s", outcome(err), sha.MatchString(variant.ID), variant.Config["Cmd"])
	_, err = p.c.InspectImageVariant(p.ctx, p.base, docker.Platform{OS: "windows", Architecture: "amd64"})
	p.line("inspect absent variant: %s", outcome(err))
	unmade := p.name("unmade") + ":tag"
	err = p.c.Tag(p.ctx, p.name("missing-image"), unmade)
	if err == nil {
		p.delImage(p.t, unmade)
	}
	p.line("tag missing image: %s", outcome(err))
	for _, x := range []struct{ label, ref string }{{"pin", p.base}, {"missing tag", "alpine:" + p.name("missing")}} {
		d, err := p.c.DistributionInspect(p.ctx, x.ref, "")
		if err != nil {
			p.line("distribution %s: %s", x.label, outcome(err))
			continue
		}
		listed := func(arch string) bool {
			return slices.ContainsFunc(d.Platforms, func(p docker.Platform) bool { return p.OS == "linux" && p.Architecture == arch })
		}
		p.line("distribution %s: digest valid=%t matches pin=%t linux/amd64=%t linux/arm64=%t", x.label, sha.MatchString(d.Descriptor.Digest), strings.HasSuffix(p.base, "@"+d.Descriptor.Digest), listed("amd64"), listed("arm64"))
	}
}

var transientID = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
var sha = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func defaults(p *parity) {
	fields := map[string]any{"Entrypoint": []string{"/bin/sh", "-c"}, "Cmd": []string{"exit 17"}, "Labels": map[string]any{"from-image": "yes", "override": "old"}, "Env": []string{alpinePath, "INHERIT=yes", "OVERRIDE=old"}, "Volumes": map[string]any{"/image-data": map[string]any{}}, "Healthcheck": map[string]any{"Test": []string{"CMD", "true"}, "Interval": int64(time.Second)}, "StopSignal": "SIGUSR1"}
	ref := p.name("defaults") + ":fixture"
	donor := p.create("donor", nil)

	_, err := p.c.InspectImage(p.ctx, ref)
	if !docker.IsNotFound(err) {
		p.t.Fatalf("new fixture tag already used or unavailable: %v", err)
	}
	res, err := p.c.Request(p.ctx, "POST", p.api+"/commit?"+url.Values{"container": {donor}, "repo": {p.name("defaults")}, "tag": {"fixture"}}.Encode(), fields)
	p.must(err)
	res.Body.Close()
	p.delImage(p.t, ref)

	id := p.create("inherited", map[string]any{"Image": ref, "Env": []string{"OVERRIDE=new", "OWN=yes"}, "Labels": map[string]string{"override": "new"}, "Volumes": map[string]any{"/own-data": map[string]any{}}})
	spec, err := p.c.InspectSpec(p.ctx, id)
	p.must(err)
	p.line("inspect spec: same container=%t name=%t image valid=%t created=%s state=%s", spec.ID == id, spec.Name == "/"+p.name("inherited"), sha.MatchString(spec.Image), stamp(spec.Created), spec.State.Status)
	for _, k := range []string{"Cmd", "Entrypoint", "Env", "Labels", "Volumes", "Healthcheck", "StopSignal"} {
		var value any
		if raw := spec.Config[k]; len(raw) > 0 {
			p.must(json.Unmarshal(raw, &value))
		}
		if labels, ok := value.(map[string]any); k == "Labels" && ok && labels[runLabel] == p.suffix {
			labels[runLabel] = "RUN"
		}
		data, err := json.Marshal(value)
		p.must(err)
		p.line("%s = %s", k, data)
	}
	p.line("anonymous mounts: %s", p.mounts(spec.Mounts))
}
func (p *parity) mounts(mounts []docker.MountPoint) string {
	var result []string
	for _, m := range mounts {
		source := "absent"
		switch {
		case filepath.IsAbs(m.Source):
			source = "absolute path"
		case m.Source != "" && m.Source == m.Name:
			source = "volume name"
		case m.Source != "":
			source = "relative path"
		}
		result = append(result, fmt.Sprintf("%s %s rw=%t name=%t source=%s", m.Destination, m.Type, m.RW, m.Name != "", source))
	}
	slices.Sort(result)
	return fmt.Sprint(result)
}
