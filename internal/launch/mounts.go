package launch

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/helper"
	"github.com/Crunging/Ludock/internal/identity"
)

var ErrUnverifiedMount = apperr.New("UNVERIFIED_DATA_MOUNT", 409,
	"Ludock couldn’t check one of the server’s data folders, so it went no further. Each must be a real folder rather than a link to one, and a Docker volume must be a plain local one.")

// ErrHelperFailed is Docker answering with an error while Ludock creates,
// starts or reads one of its helpers.
var ErrHelperFailed = apperr.New("DOCKER_HELPER_FAILED", 502,
	"Docker reported an error when Ludock started its helper for the server’s files, so Ludock went no further. Try again in a moment; if it keeps happening, check Docker.")

// HelperFailed reports a Docker call made for a helper: a public error stays
// as it is, a request Docker never answered stays a Docker error so callers
// can wait it out, and any answer refusing it becomes ErrHelperFailed.
func HelperFailed(err error) error {
	if err == nil {
		return nil
	}
	if _, public := apperr.As(err); public || errors.Is(err, context.Canceled) {
		return err
	}
	if docker.Unavailable(err) && docker.StatusCode(err) < 500 {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrDockerTimeout
	}
	return ErrHelperFailed
}

// Proof keeps a validator alive. Its pinned descriptors prevent source
// inode reuse until Cleanup.
type Proof struct {
	Identities map[string]helper.MountIdentity
	Cleanup    func()
}

// HelperLimits are the resource limits of helper containers. Go runtimes
// start several threads, so the PID limit leaves room for them.
const (
	helperPids    = 64
	helperMemory  = 256 * 1024 * 1024
	helperCPUNano = 1_000_000_000
)

// InternalLabel marks Ludock's helper containers, which discovery ignores,
// with the kind of helper as its value.
const InternalLabel = "ludock.internal"

const (
	BackupHelper   = "backup-helper"
	FileHelper     = "file-helper"
	ConsoleHelper  = "console-helper"
	MountValidator = "mount-validator"
)

// HelperLabels are the labels of a helper of kind.
func HelperLabels(kind string) map[string]string {
	return map[string]string{"ludock.enable": "false", InternalLabel: kind}
}

// FirstBytes keeps the first Limit bytes written to it, for reading while a
// stream may still write.
type FirstBytes struct {
	Limit int
	mu    sync.Mutex
	data  []byte
}

func (b *FirstBytes) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p[:min(len(p), max(0, b.Limit-len(b.data)))]...)
	return len(p), nil
}

func (b *FirstBytes) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

// FileExit is how a file helper's command ended once its stream did: an
// error when Docker is away, lost the command with a restart, or ended it
// without running the helper, which reports each failure of its own on
// stderr; otherwise its exit code, or -1 when Docker can't say.
func FileExit(ctx context.Context, client *docker.Client, execID string, stderr *FirstBytes) (int, error) {
	// Docker can close the stream a moment before it records the exit.
	result, err := awaitExit(docker.Promptly(context.WithoutCancel(ctx)), context.Background(), client, execID)
	if docker.Unavailable(err) {
		return 0, err
	}
	if docker.IsNotFound(err) {
		return 0, docker.ErrRequestFailed
	}
	if err != nil || result.Running || result.ExitCode == nil {
		return -1, nil
	}
	// Docker never ends a command with the helper's own refusal.
	code := *result.ExitCode
	if code != 0 && code != helper.FileMounted && !strings.Contains(stderr.String(), helper.FileFailure) {
		return 0, docker.ErrRequestFailed
	}
	return code, nil
}

// HelperHost is the hardened host configuration of a helper: no network, a
// read-only root, every capability dropped but caps, no privilege gain,
// bounded resources, no stored output, and removal once it exits.
func HelperHost(mounts []docker.MountSettings, caps ...string) *docker.HostConfig {
	return &docker.HostConfig{Mounts: mounts, NetworkMode: "none", ReadonlyRootfs: true, AutoRemove: true,
		CapDrop: []string{"ALL"}, CapAdd: caps, SecurityOpt: []string{"no-new-privileges"},
		PidsLimit: helperPids, Memory: helperMemory, NanoCpus: helperCPUNano, LogConfig: NoLogs}
}

// HelperEnv keeps helper Go runtimes small.
var HelperEnv = []string{"GOMAXPROCS=1", "GOMEMLIMIT=96MiB"}

// NoLogs keeps Docker's logging driver from storing a helper's output, such
// as a game console's raw reply, before Ludock redacts it. Attach and exec
// streams still work; only the mount validator, read through its logs,
// keeps logging.
var NoLogs = &docker.LogConfig{Type: "none"}

var digits = regexp.MustCompile(`^\d+$`)

func trimSlash(value string) string { return strings.TrimSuffix(path.Clean(value), "/") }

// MountProof verifies volume drivers and pins bind sources and volume
// subpaths through a private validator that sees only directory device and
// inode numbers. Docker follows links inside a volume to mount a subpath;
// the validator refuses links, so a helper's mount must prove it got the
// real folder at that path. It never runs user commands, reads game files,
// or exposes its host mount to a file endpoint. operationID, when set, labels the validator for recovery and
// makes cleanup retry until it is gone.
func MountProof(ctx context.Context, client *docker.Client, images *Images, mounts []identity.Mount, operationID string) (*Proof, error) {
	sources, err := MountSources(ctx, client, mounts)
	if err != nil {
		return nil, err
	}
	return ProveSources(ctx, client, images, sources, operationID)
}

// MountSources verifies volume drivers, MountProof's first step, and returns
// the folders left to pin.
func MountSources(ctx context.Context, client *docker.Client, mounts []identity.Mount) ([]helper.MountSource, error) {
	var sources []helper.MountSource
	for _, mount := range mounts {
		if mount.Type != "volume" {
			continue
		}
		name := mount.Name
		if name == "" {
			name = mount.Source
		}
		if name == "" || strings.Contains(name, "/") {
			return nil, ErrUnverifiedMount
		}
		info, err := client.InspectVolume(ctx, name)
		if err != nil && !docker.IsNotFound(err) {
			return nil, HelperFailed(err)
		}
		if err != nil || info.Driver != "local" || len(info.Options) > 0 {
			return nil, ErrUnverifiedMount
		}
		if mount.Subpath != "" {
			if !strings.HasPrefix(info.Mountpoint, "/") {
				return nil, ErrUnverifiedMount
			}
			sources = append(sources, helper.MountSource{Source: trimSlash(path.Join(info.Mountpoint, mount.Subpath)),
				Destination: trimSlash(mount.Destination)})
		}
	}
	for _, mount := range mounts {
		if mount.Type == "bind" {
			sources = append(sources, helper.MountSource{Source: trimSlash(mount.Source), Destination: trimSlash(mount.Destination)})
		}
	}
	return sources, nil
}

// ProveSources pins the folders MountSources returned, MountProof's second
// step.
func ProveSources(ctx context.Context, client *docker.Client, images *Images, sources []helper.MountSource, operationID string) (*Proof, error) {
	if len(sources) == 0 {
		return &Proof{Identities: map[string]helper.MountIdentity{}, Cleanup: func() {}}, nil
	}
	image, err := images.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	timeout := strconv.Itoa(35 * 60 * 1000)
	labels := HelperLabels(MountValidator)
	if operationID != "" {
		timeout = "0"
		labels["ludock.operation"] = operationID
	}
	// The create is bounded on its own: a backup or restore may already have
	// stopped the game and hold its locks. The name finds a validator Docker
	// created without answering.
	name := "ludock-validator-" + randomSuffix()
	creating, cancel := context.WithTimeout(context.WithoutCancel(ctx), createLimit)
	host := HelperHost([]docker.MountSettings{{Type: "bind", Source: "/", Target: helper.HostRoot, ReadOnly: true,
		BindOptions: &docker.BindOptions{ReadOnlyForceRecursive: true}}}, "DAC_READ_SEARCH")
	// Its result is read through its logs.
	host.Memory, host.LogConfig = 128*1024*1024, nil
	id, err := client.CreateHelper(creating, docker.ContainerCreate{Name: name,
		Image: image, Entrypoint: []string{helper.Binary}, Cmd: helper.Command("mount-proof", sources, timeout)[1:],
		User: "0", Labels: labels, Env: HelperEnv, HostConfig: host})
	timedOut := creating.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		// Validators only read, so removal need not hold the caller.
		removing, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		client.RemoveHelper(removing, name)
		done()
		if timedOut {
			return nil, ErrDockerTimeout
		}
		return nil, HelperFailed(err)
	}
	cleanup := func() {
		if operationID != "" {
			client.RemoveOperationHelper(id)
		} else {
			Step(context.WithoutCancel(ctx), "removing a mount validator", func(ctx context.Context) error { return client.RemoveHelper(ctx, id) })
		}
	}
	identities, err := readProof(ctx, client, id, sources)
	if err != nil {
		cleanup()
		return nil, HelperFailed(err)
	}
	return &Proof{Identities: identities, Cleanup: cleanup}, nil
}

func readProof(ctx context.Context, client *docker.Client, id string, sources []helper.MountSource) (map[string]helper.MountIdentity, error) {
	if err := Step(ctx, "starting a mount validator", func(ctx context.Context) error { return client.Start(ctx, id) }); err != nil {
		return nil, err
	}
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	logs, err := client.Logs(deadline, id, docker.LogsOptions{Follow: true, Stdout: true, Tail: 10})
	// A validator that refuses exits at once, and Docker may remove it first.
	if docker.IsNotFound(err) {
		return nil, ErrUnverifiedMount
	}
	if err != nil && deadline.Err() != nil && ctx.Err() == nil {
		return nil, ErrDockerTimeout
	}
	if err != nil {
		return nil, HelperFailed(err)
	}
	defer logs.Close()
	stdout := docker.Stdout(logs)
	defer stdout.Close()
	reader := bufio.NewReaderSize(stdout, 16384)
	line, err := reader.ReadSlice('\n')
	if err != nil && deadline.Err() != nil && ctx.Err() == nil {
		return nil, ErrDockerTimeout
	}
	// A validator always prints a line, so an end without one means it died;
	// any other read error is Docker's.
	if errors.Is(err, io.EOF) {
		return nil, ErrUnverifiedMount
	}
	if err != nil {
		return nil, HelperFailed(err)
	}
	var result struct {
		Identities map[string]helper.MountIdentity `json:"identities"`
	}
	if json.Unmarshal(line, &result) != nil || result.Identities == nil {
		return nil, ErrUnverifiedMount
	}
	for _, source := range sources {
		identity, ok := result.Identities[source.Destination]
		if !ok || !digits.MatchString(identity.Dev) || !digits.MatchString(identity.Ino) {
			return nil, ErrUnverifiedMount
		}
	}
	return result.Identities, nil
}

// AssertMountIdentities checks, inside a data helper, that each projected
// mount is the directory the validator pinned. Keep the proof alive until the
// data helper is removed.
func AssertMountIdentities(ctx context.Context, client *docker.Client, container string, identities map[string]helper.MountIdentity) error {
	if len(identities) == 0 {
		return nil
	}
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := Exec(deadline, client, container, ExecOptions{Cmd: helper.Command("mount-identities", identities), Errors: identityErrors})
	return HelperFailed(err)
}

// identityErrors keep a mismatch, exit 1, a mount refusal.
var identityErrors = &ExecErrors{Timeout: ErrDockerTimeout, Failed: ErrHelperFailed, Unsafe: ErrHelperFailed, OutputLimit: ErrHelperFailed,
	Exits: map[int]*apperr.Error{1: ErrUnverifiedMount}}

// createLimit bounds a validator's create; tests shorten it.
var createLimit = 2 * time.Minute

func randomSuffix() string {
	bytes := make([]byte, 8)
	rand.Read(bytes)
	return hex.EncodeToString(bytes)
}
