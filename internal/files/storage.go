package files

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/games"
	"github.com/Crunging/Ludock/internal/helper"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/launch"
	"github.com/Crunging/Ludock/internal/logging"
	"github.com/Crunging/Ludock/internal/self"
	"github.com/Crunging/Ludock/internal/textutil"
)

var log = logging.New("files")

var messages = map[string]string{
	"INVALID_PATH":                "Invalid file path",
	"INVALID_NAME":                "Invalid file or folder name",
	"RESERVED_NAME":               "Names starting with .ludock- are kept for Ludock’s own work folders. Choose another name.",
	"ROOT_NOT_FOUND":              "That data folder isn’t available. Reload the page.",
	"ROOT_MUTATION":               "A data folder itself can’t be renamed, moved, or deleted here",
	"ROOT_DOWNLOAD":               "Choose a file or folder to download",
	"UNSAFE_OR_CHANGED_FILE_PATH": "The path changed, is unsafe, or cannot be accessed",
	"FILE_TARGET_CHANGED":         "The server changed while preparing file access. Refresh and try again.",
	"FILE_ROOT_CHANGED":           "The data folder changed. Refresh and try again.",
	"FILE_OPERATION_TIMEOUT":      "The file change took too long. Refresh and try again.",
	"INVALID_FILE_VERSION":        "Reopen the file before saving it",
	"INVALID_SELECTION":           "Choose fewer items, up to 500 in one folder",
	"MOVE_INTO_ITSELF":            "A folder can’t be moved into itself",
	"MOVE_SAME_FOLDER":            "Choose a different folder to move to",
}

// Error builds a file error with its public message.
func Error(code string, status int) *apperr.Error {
	message, ok := messages[code]
	if !ok {
		message = "The file change failed"
	}
	return apperr.New(code, status, message)
}

// PreviewLimit is the largest file shown inline; larger or binary files are
// downloaded instead.
const PreviewLimit = 512 * 1024

type Target struct {
	// ServerID is the logical server, which records outlive containers by.
	ServerID    string
	ContainerID string
	Name        string
	GameType    string
	Roots       []Root
}

// Service accesses server files through helper containers.
type Service struct {
	DB     *db.DB
	Docker *docker.Client
	Images *launch.Images
	// Own is Ludock's own container, whose folders no server may offer.
	Own *self.Container
	// Managed reports whether Ludock manages a container, including an
	// administrator's choice; nil reads its labels and image alone.
	Managed func(ctx context.Context, info *docker.ContainerInspect) (bool, error)
	// ListerIdle is how long a listing helper is kept after its last use; zero
	// means 30 seconds.
	ListerIdle time.Duration

	mu sync.Mutex
	// listers are idle read-only helpers kept for the next listing of the
	// same root, by container and root path.
	listers map[string]*lister
	// discarding counts the helpers being removed in the background.
	discarding sync.WaitGroup
}

const listerIdle = 30 * time.Second

type lister struct {
	access *Access
	timer  *time.Timer
}

// MaxPath bounds the canonical path below a root that any file change, as
// composed from its parts, may use: Linux's PATH_MAX, 4096 bytes. A file
// deeper than that can't be opened by path, by the game or the host's
// tools, in one call, and the bound keeps helper arguments and audit rows
// small. Requests longer only in their spelling, such as "./" repeated, are
// still accepted.
const MaxPath = helper.MaxPath

// errLongPath refuses a composed path past MaxPath.
func errLongPath() error { return Error("INVALID_PATH", 400) }

func NormalizeRelativePath(value string) (string, error) {
	if strings.Contains(value, "\x00") || strings.HasPrefix(value, "/") || slices.Contains(strings.Split(value, "/"), "..") {
		return "", Error("INVALID_PATH", 400)
	}
	if value == "" {
		value = "."
	}
	normalized := path.Clean(value)
	if normalized == "." {
		normalized = ""
	}
	if normalized == ".." || strings.HasPrefix(normalized, "../") {
		return "", Error("INVALID_PATH", 400)
	}
	if slices.ContainsFunc(strings.Split(normalized, "/"), helper.Reserved) {
		return "", Error("RESERVED_NAME", 400)
	}
	if len(normalized) > MaxPath {
		return "", errLongPath()
	}
	return normalized, nil
}

const MaxNameLength = 255

// ValidateName rejects names that are empty, padded, contain separators or
// control characters (which also forge terminal output in logs), are longer
// than 255 characters, or are Ludock's own.
func ValidateName(name string) error {
	if helper.Reserved(name) {
		return Error("RESERVED_NAME", 400)
	}
	if name == "" || textutil.Length(name) > MaxNameLength || name == "." || name == ".." || strings.Contains(name, "/") ||
		strings.TrimSpace(name) != name || strings.IndexFunc(name, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return Error("INVALID_NAME", 400)
	}
	return nil
}

func joinRelative(parent, name string) string {
	if parent == "" {
		return name
	}
	return path.Join(parent, name)
}

// joinChecked is joinRelative for a normalized parent and a valid name,
// refusing a path past MaxPath.
func joinChecked(parent, name string) (string, error) {
	if joined := joinRelative(parent, name); len(joined) <= MaxPath {
		return joined, nil
	}
	return "", errLongPath()
}

func resolve(target Target, rootID, relative string) (Root, string, error) {
	index := slices.IndexFunc(target.Roots, func(root Root) bool { return root.ID == rootID })
	if index < 0 {
		return Root{}, "", Error("ROOT_NOT_FOUND", 404)
	}
	normalized, err := NormalizeRelativePath(relative)
	return target.Roots[index], normalized, err
}

// Access is a running file helper bound to one root.
type Access struct {
	service      *Service
	container    string
	blocked      []string
	mounts       []string
	assertAccess func() error
	cleanupOnce  sync.Once
	cleanupErr   error
	proof        *launch.Proof
	// signature is the game container the helper's mounts were proven for,
	// and startedAt its run: a restart may follow a host folder's
	// replacement, which a running helper's bind mount would not see.
	signature string
	startedAt string
}

// Cleanup removes the helper and its validator. retry keeps trying until
// Docker confirms removal, for work that may still be writing.
func (a *Access) Cleanup(retry bool) error {
	a.cleanupOnce.Do(func() {
		if a.proof != nil {
			defer a.proof.Cleanup()
		}
		if retry {
			a.service.Docker.RemoveOperationHelper(a.container)
			return
		}
		a.cleanupErr = launch.Step(context.Background(), "removing a file helper", func(ctx context.Context) error {
			return a.service.Docker.RemoveHelper(ctx, a.container)
		})
	})
	return a.cleanupErr
}

// discard is Cleanup for a helper that no longer writes, which its caller
// needn't wait for. One Docker can't remove exits on its own.
func (a *Access) discard() {
	a.service.discarding.Go(func() {
		if a.Cleanup(false) != nil {
			log.Warn("Failed to remove a file helper")
		}
	})
}

// finish ends a change. A failed one may still be writing, so its helper is
// removed before finish returns.
func (a *Access) finish(err error) {
	if err != nil {
		a.Cleanup(true)
		return
	}
	a.discard()
}

func (a *Access) request(ctx context.Context, request helper.FileRequest, input io.Reader, trailer []byte) ([]byte, error) {
	return a.exec(ctx, request, launch.ExecOptions{Input: input, Trailer: trailer})
}

func (a *Access) exec(ctx context.Context, request helper.FileRequest, options launch.ExecOptions) ([]byte, error) {
	request.Blocked, request.Mounts = a.blocked, a.mounts
	options.Cmd, options.AssertAccess = helper.Command("file", request), a.assertAccess
	return launch.Exec(ctx, a.service.Docker, a.container, options)
}

// signature is what must not change while file access is prepared.
func signature(info *docker.ContainerInspect) string {
	labels := make([][2]string, 0, len(info.Config.Labels))
	for key, value := range info.Config.Labels {
		labels = append(labels, [2]string{key, value})
	}
	sort.Slice(labels, func(i, j int) bool { return labels[i][0] < labels[j][0] })
	mounts := slices.Clone(info.Mounts)
	sort.SliceStable(mounts, func(i, j int) bool { return mounts[i].Destination < mounts[j].Destination })
	encoded, _ := json.Marshal([]any{info.ID, info.Name, info.Config.Image, labels, mounts})
	return string(encoded)
}

// OwnerMount is the deepest mount containing rootPath.
func OwnerMount(rootPath string, mounts []identity.Mount) *identity.Mount {
	var owner *identity.Mount
	for index := range mounts {
		mount := &mounts[index]
		if Within(rootPath, normalizedMountPath(mount.Destination)) &&
			(owner == nil || textutil.Length(mount.Destination) > textutil.Length(owner.Destination)) {
			owner = mount
		}
	}
	return owner
}

func (s *Service) managed(ctx context.Context, info *docker.ContainerInspect) (bool, error) {
	if s.Managed != nil {
		return s.Managed(ctx, info)
	}
	return games.Evaluate(info.Config.Image, info.Config.Labels).Eligible, nil
}

// An older helper could accept a write while ignoring its preconditions.
func (s *Service) acquireCurrentHelper(ctx context.Context, target Target, root Root, assertAccess func() error) (*Access, error) {
	access, err := s.Acquire(ctx, target, root, false, assertAccess)
	if err != nil {
		return nil, err
	}
	if err := s.Images.Speaks(func() ([]byte, error) {
		return access.request(ctx, helper.FileRequest{Operation: "version", Root: root.Path}, nil, nil)
	}); err != nil {
		access.Cleanup(true)
		return nil, err
	}
	return access, nil
}

// Acquire starts a helper with only the root's own mount and its safe
// nested mounts, read-only when readOnly. Unsafe nested mounts are blocked.
// After the helper's mounts are pinned it proves the game still owns the
// exact binding that was inspected, since an external manager could have
// replaced it and reused its volume names meanwhile.
func (s *Service) Acquire(ctx context.Context, target Target, root Root, readOnly bool, assertAccess func() error) (*Access, error) {
	inspection, err := s.Docker.Inspect(ctx, target.ContainerID)
	if err != nil {
		return nil, err
	}
	if inspection.ID != target.ContainerID || strings.TrimPrefix(inspection.Name, "/") != target.Name {
		return nil, Error("FILE_TARGET_CHANGED", 409)
	}
	if managed, err := s.managed(ctx, inspection); err != nil {
		return nil, err
	} else if !managed {
		return nil, Error("FILE_TARGET_CHANGED", 409)
	}
	own, err := s.Own.Read(ctx)
	if err != nil {
		return nil, err
	}
	mounts := identity.DockerMounts(inspection)
	fresh := Roots(target.GameType, inspection.Config.Labels, mounts, own)
	if !slices.ContainsFunc(fresh, func(candidate Root) bool { return candidate.Path == root.Path }) {
		return nil, Error("FILE_ROOT_CHANGED", 409)
	}
	owner := OwnerMount(root.Path, mounts)
	if owner == nil || !SafeWritableDataMount(*owner, own) {
		return nil, Error("FILE_ROOT_CHANGED", 409)
	}
	var children []identity.Mount
	for _, mount := range mounts {
		if mount != *owner && Within(normalizedMountPath(mount.Destination), root.Path) {
			children = append(children, mount)
		}
	}
	var blocked []string
	for _, mount := range children {
		if !SafeWritableDataMount(mount, own) {
			blocked = append(blocked, normalizedMountPath(mount.Destination))
		}
	}
	selected := []identity.Mount{*owner}
	var nested []string
	for _, mount := range children {
		destination := normalizedMountPath(mount.Destination)
		if SafeWritableDataMount(mount, own) && !slices.ContainsFunc(blocked, func(b string) bool { return Within(destination, b) }) {
			selected = append(selected, mount)
			nested = append(nested, destination)
		}
	}
	// Every other mount in the owner's is left out of the helper too, which
	// then sees the owner's own entry at its destination. On storage that
	// matches names case-insensitively, the root's spelling can lead there,
	// so the helper excludes those by identity as well.
	ownerPath := normalizedMountPath(owner.Destination)
	for _, mount := range mounts {
		destination := normalizedMountPath(mount.Destination)
		if mount != *owner && Within(destination, ownerPath) && !slices.Contains(nested, destination) && !slices.Contains(blocked, destination) {
			blocked = append(blocked, destination)
		}
	}
	var projections []docker.MountSettings
	var proofMounts []identity.Mount
	for _, mount := range selected {
		source := mount.Source
		if mount.Type == "volume" {
			if mount.Name != "" {
				source = mount.Name
			}
			if strings.Contains(source, "/") {
				return nil, Error("UNIDENTIFIED_VOLUME", 409)
			}
		}
		projection := docker.MountSettings{Type: mount.Type, Source: source, Target: normalizedMountPath(mount.Destination), ReadOnly: readOnly}
		if mount.Type == "bind" {
			projection.BindOptions = &docker.BindOptions{Propagation: "rprivate", NonRecursive: true}
		}
		// NoCopy: Docker never fills an empty folder from the helper's image.
		if mount.Type == "volume" {
			projection.VolumeOptions = &docker.VolumeOptions{NoCopy: true, Subpath: mount.Subpath}
		}
		projections = append(projections, projection)
		proofMounts = append(proofMounts, identity.Mount{Type: mount.Type, Source: mount.Source, Destination: mount.Destination, Name: mount.Name,
			Subpath: mount.Subpath})
	}
	image, err := s.Images.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	sources, err := launch.MountSources(ctx, s.Docker, proofMounts)
	if err != nil {
		return nil, err
	}
	capabilities := []string{"DAC_OVERRIDE", "CHOWN"}
	if readOnly {
		capabilities = []string{"DAC_OVERRIDE"}
	}
	// The helper starts while its validator pins the same folders. It only
	// idles until prepare has compared them.
	var proof *launch.Proof
	var proofErr error
	proven := make(chan struct{})
	go func() {
		defer close(proven)
		proof, proofErr = launch.ProveSources(ctx, s.Docker, s.Images, sources, "")
	}()
	id, err := s.Docker.CreateHelper(ctx, docker.ContainerCreate{
		Image: image, Entrypoint: []string{helper.Binary}, Cmd: []string{"helper", "idle", "2100000"}, User: "0",
		Labels: launch.HelperLabels(launch.FileHelper), Env: launch.HelperEnv,
		HostConfig: launch.HelperHost(projections, capabilities...),
	})
	created := err == nil
	if created {
		err = launch.Step(ctx, "starting a file helper", func(ctx context.Context) error { return s.Docker.Start(ctx, id) })
	}
	<-proven
	access := &Access{service: s, container: id, blocked: blocked, mounts: nested, assertAccess: assertAccess, proof: proof}
	// Docker refuses a missing folder too, but the validator says it plainly.
	if err = cmp.Or(proofErr, launch.HelperFailed(err)); err == nil {
		err = s.prepare(ctx, access, root, inspection)
	}
	if err != nil {
		if created {
			access.discard()
		} else if proof != nil {
			proof.Cleanup()
		}
		return nil, err
	}
	access.signature, access.startedAt = signature(inspection), inspection.State.StartedAt
	return access, nil
}

// acquireLister reuses an idle read-only helper for the root when the game
// container is still exactly the one its mounts were proven for, or
// acquires a new one. release returns it for reuse after a success.
func (s *Service) acquireLister(ctx context.Context, target Target, root Root, assertAccess func() error) (*Access, func(ok bool), error) {
	key := target.ContainerID + "\x00" + root.Path
	s.mu.Lock()
	idle := s.listers[key]
	delete(s.listers, key)
	s.mu.Unlock()
	if idle != nil {
		// Taken from the map, the helper is this caller's to reuse or remove.
		if idle.timer.Stop() && s.reusable(ctx, target, root, idle.access) {
			idle.access.assertAccess = assertAccess
			return idle.access, s.releaser(key, idle.access), nil
		}
		idle.access.discard()
	}
	access, err := s.Acquire(ctx, target, root, true, assertAccess)
	if err != nil {
		return nil, nil, err
	}
	return access, s.releaser(key, access), nil
}

// Ready reports whether a listing helper is kept for the root, so a listing
// needn't start one.
func (s *Service) Ready(containerID string, root Root) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listers[containerID+"\x00"+root.Path] != nil
}

func (s *Service) reusable(ctx context.Context, target Target, root Root, access *Access) bool {
	inspection, err := s.Docker.Inspect(ctx, target.ContainerID)
	if err != nil || inspection.ID != target.ContainerID || strings.TrimPrefix(inspection.Name, "/") != target.Name ||
		signature(inspection) != access.signature || inspection.State.StartedAt != access.startedAt {
		return false
	}
	// A helper that can't be confirmed is replaced; Acquire reports why.
	if managed, err := s.managed(ctx, inspection); err != nil || !managed {
		return false
	}
	own, err := s.Own.Read(ctx)
	if err != nil {
		return false
	}
	fresh := Roots(target.GameType, inspection.Config.Labels, identity.DockerMounts(inspection), own)
	if !slices.ContainsFunc(fresh, func(candidate Root) bool { return candidate.Path == root.Path }) {
		return false
	}
	helper, err := s.Docker.Inspect(ctx, access.container)
	return err == nil && helper.State.Running
}

func (s *Service) releaser(key string, access *Access) func(ok bool) {
	return func(ok bool) {
		access.assertAccess = nil
		s.mu.Lock()
		if !ok || s.listers[key] != nil {
			s.mu.Unlock()
			access.discard()
			return
		}
		if s.listers == nil {
			s.listers = map[string]*lister{}
		}
		entry := &lister{access: access}
		idle := s.ListerIdle
		if idle <= 0 {
			idle = listerIdle
		}
		entry.timer = time.AfterFunc(idle, func() {
			s.mu.Lock()
			current := s.listers[key] == entry
			if current {
				delete(s.listers, key)
			}
			s.mu.Unlock()
			if current {
				access.Cleanup(false)
			}
		})
		s.listers[key] = entry
		s.mu.Unlock()
	}
}

func (s *Service) Close() {
	s.mu.Lock()
	listers := s.listers
	s.listers = nil
	s.mu.Unlock()
	for _, entry := range listers {
		entry.timer.Stop()
		entry.access.discard()
	}
	s.discarding.Wait()
}

// RemoveLeftovers removes file helpers left by an earlier process, which may
// still be writing, and their mount validators, which can read the whole host.
// One Ludock runs per Docker host, so at startup every one is left over.
// Startup keeps the lock fence until this succeeds.
func (s *Service) RemoveLeftovers(ctx context.Context) error {
	for _, kind := range []string{launch.FileHelper, launch.MountValidator} {
		helpers, err := s.Docker.ListContainers(ctx, true, docker.Filters{"label": {launch.InternalLabel + "=" + kind}})
		if err != nil {
			return err
		}
		for _, candidate := range helpers {
			if candidate.Labels[launch.InternalLabel] != kind {
				continue
			}
			if err := s.Docker.RemoveHelper(ctx, candidate.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// prepare checks a started helper before its first request. The checks only
// read, so they run together.
func (s *Service) prepare(ctx context.Context, access *Access, root Root, inspection *docker.ContainerInspect) error {
	var checks sync.WaitGroup
	var identities, safe, changed error
	checks.Go(func() {
		identities = launch.AssertMountIdentities(ctx, s.Docker, access.container, access.proof.Identities)
	})
	checks.Go(func() {
		_, safe = access.request(ctx, helper.FileRequest{Operation: "check", Root: root.Path}, nil, nil)
	})
	// Read after the helper's mounts were pinned, when it started.
	fresh, err := s.Docker.Inspect(ctx, inspection.ID)
	if err != nil || signature(fresh) != signature(inspection) {
		changed = Error("FILE_TARGET_CHANGED", 409)
	}
	checks.Wait()
	return cmp.Or(identities, safe, changed)
}

type Listing struct {
	Root    Root
	Path    string
	Entries []helper.FileEntry
}

// List lists a directory in the helper's order; callers sort what they show.
func (s *Service) List(ctx context.Context, target Target, rootID, relative string, assertAccess func() error) (*Listing, error) {
	root, normalized, err := resolve(target, rootID, relative)
	if err != nil {
		return nil, err
	}
	access, release, err := s.acquireLister(ctx, target, root, assertAccess)
	if err != nil {
		return nil, err
	}
	out, err := access.request(ctx, helper.FileRequest{Operation: "list", Root: root.Path, Path: normalized}, nil, nil)
	release(err == nil)
	if err != nil {
		return nil, err
	}
	if assertAccess != nil {
		if err := assertAccess(); err != nil {
			return nil, err
		}
	}
	var entries []helper.FileEntry
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, Error("FILE_OPERATION_FAILED", 409)
	}
	return &Listing{Root: root, Path: normalized, Entries: entries}, nil
}

// Space measures the filesystem under a root, reusing an idle listing
// helper when one is kept for it.
func (s *Service) Space(ctx context.Context, target Target, rootID string, assertAccess func() error) (*helper.FileSpace, error) {
	root, _, err := resolve(target, rootID, "")
	if err != nil {
		return nil, err
	}
	access, release, err := s.acquireLister(ctx, target, root, assertAccess)
	if err != nil {
		return nil, err
	}
	out, err := access.request(ctx, helper.FileRequest{Operation: "space", Root: root.Path}, nil, nil)
	release(err == nil)
	if err != nil {
		return nil, err
	}
	var space helper.FileSpace
	if err := json.Unmarshal(out, &space); err != nil || space.Total <= 0 {
		return nil, Error("FILE_OPERATION_FAILED", 409)
	}
	return &space, nil
}

// Mkdir creates a folder owned like its parent.
func (s *Service) Mkdir(ctx context.Context, target Target, rootID, parent, name string, assertAccess func() error) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	// Joining would clean away a parent's ".." before it is checked.
	folder, err := NormalizeRelativePath(parent)
	if err != nil {
		return err
	}
	root, normalized, err := resolve(target, rootID, joinRelative(folder, name))
	if err != nil {
		return err
	}
	access, err := s.Acquire(ctx, target, root, false, assertAccess)
	if err != nil {
		return err
	}
	_, err = access.request(ctx, helper.FileRequest{Operation: "mkdir", Root: root.Path, Path: normalized}, nil, nil)
	access.finish(err)
	return err
}

func invalidDeleteType(kind string) bool {
	return kind != "file" && kind != "directory" && kind != "symlink"
}

// Delete removes a file or folder. A failed change, here and in Mkdir and
// Rename, may still be running when Docker is unavailable, so its helper is
// removed before returning.
func (s *Service) Delete(ctx context.Context, target Target, rootID, relative, kind string, assertAccess func() error) error {
	root, normalized, err := resolve(target, rootID, relative)
	if err != nil {
		return err
	}
	if normalized == "" {
		return Error("ROOT_MUTATION", 400)
	}
	if invalidDeleteType(kind) {
		return launch.ErrTypeChanged
	}
	access, err := s.acquireCurrentHelper(ctx, target, root, assertAccess)
	if err != nil {
		return err
	}
	_, err = access.request(ctx, helper.FileRequest{Operation: "delete", Root: root.Path, Path: normalized, DeleteTypes: []string{kind}}, nil, nil)
	access.finish(err)
	return err
}

// Rename renames an entry within its folder.
func (s *Service) Rename(ctx context.Context, target Target, rootID, relative, newName string, assertAccess func() error) error {
	if err := ValidateName(newName); err != nil {
		return err
	}
	root, normalized, err := resolve(target, rootID, relative)
	if err != nil {
		return err
	}
	if normalized == "" {
		return Error("ROOT_MUTATION", 400)
	}
	dir := path.Dir(normalized)
	if dir == "." {
		dir = ""
	}
	destination, err := joinChecked(dir, newName)
	if err != nil {
		return err
	}
	access, err := s.Acquire(ctx, target, root, false, assertAccess)
	if err != nil {
		return err
	}
	_, err = access.request(ctx, helper.FileRequest{Operation: "rename", Root: root.Path, Path: normalized,
		Destination: destination}, nil, nil)
	access.finish(err)
	return err
}

// Save replaces an existing file's content only while it still matches
// version, the Version its preview reported.
func (s *Service) Save(ctx context.Context, target Target, rootID, relative string, content []byte, version string, assertAccess func() error) error {
	expected, ok := parseVersion(version)
	if !ok {
		return Error("INVALID_FILE_VERSION", 400)
	}
	root, normalized, err := resolve(target, rootID, relative)
	if err != nil {
		return err
	}
	if normalized == "" {
		return Error("ROOT_MUTATION", 400)
	}
	return s.write(ctx, target, root, normalized, int64(len(content)), bytes.NewReader(content), &expected, assertAccess)
}

func (s *Service) write(ctx context.Context, target Target, root Root, normalized string, size int64, body io.Reader,
	expected *helper.FileVersion, assertAccess func() error) error {
	access, err := s.acquireCurrentHelper(ctx, target, root, assertAccess)
	if err != nil {
		return err
	}
	// Its own step, so what the sweep left is said even if the save fails.
	folder := path.Dir(normalized)
	if folder == "." {
		folder = ""
	}
	if _, err = access.prepareUpload(ctx, target, root, folder, nil); err != nil {
		// Its sweep may still be removing files.
		access.Cleanup(true)
		return err
	}
	uploadID := identity.NewUUID()
	_, err = access.request(ctx, helper.FileRequest{Operation: "upload", Root: root.Path, Path: normalized, Size: &size,
		UploadID: uploadID, Expected: expected}, io.LimitReader(body, size+1), []byte(uploadID))
	// A helper that finished removed its own staging file; one cut off may not
	// have, so only a failed upload sends the cleanup request.
	if err != nil {
		cleanupAccess := &Access{service: s, container: access.container, blocked: access.blocked}
		if _, cleanupErr := cleanupAccess.request(context.WithoutCancel(ctx), helper.FileRequest{Operation: "upload-cleanup",
			Root: root.Path, Path: normalized, UploadID: uploadID}, nil, nil); cleanupErr != nil {
			log.Warn("Failed to clean up an upload temporary file", logging.F("container", target.ContainerID[:min(12, len(target.ContainerID))]))
		}
	}
	// A failed upload may still be writing, so its helper is removed before
	// the locks are released, as for Delete.
	access.finish(err)
	return err
}

// Download is an open download stream. Read returns an error instead of
// EOF if the helper did not finish cleanly; Close returns a helper that
// finished cleanly for reuse and removes any other.
type Download struct {
	Name string
	Type string
	Size int64

	reader io.ReadCloser
	conn   *docker.Conn
	// exit is how the command ended (launch.FileExit), read once its
	// stream does.
	exit    func() (int, error)
	release func(ok bool)
	once    sync.Once
	timer   *time.Timer
	// unwatch stops closing the stream when the caller's context ends.
	unwatch func() bool
	done    bool
	// clean: the helper's command exited successfully after the stream
	// ended, so nothing is still running in it.
	clean bool
}

func (d *Download) Read(p []byte) (int, error) {
	n, err := d.reader.Read(p)
	if err != nil && !d.done {
		d.done = true
		code, exitErr := d.exit()
		if exitErr != nil {
			return n, exitErr
		}
		if err == io.EOF && code != 0 {
			return n, Error("UNSAFE_OR_CHANGED_FILE_PATH", 409)
		}
		d.clean = err == io.EOF
	}
	if err != nil && err != io.EOF {
		if errors.Is(err, docker.ErrIncompleteStream) {
			return n, Error("INCOMPLETE_DOWNLOAD_STREAM", 409)
		}
		if _, ok := apperr.As(err); !ok {
			return n, Error("FILE_DOWNLOAD_FAILED", 409)
		}
	}
	return n, err
}

func (d *Download) Close() error {
	d.once.Do(func() {
		d.unwatch()
		d.timer.Stop()
		d.conn.Close()
		d.reader.Close()
		d.release(d.clean)
	})
	return nil
}

// OpenDownload streams a file, or a folder as tar.
func (s *Service) OpenDownload(ctx context.Context, target Target, rootID, relative string, assertAccess func() error) (*Download, error) {
	root, normalized, err := resolve(target, rootID, relative)
	if err != nil {
		return nil, err
	}
	if normalized == "" {
		return nil, Error("ROOT_DOWNLOAD", 400)
	}
	access, release, err := s.acquireLister(ctx, target, root, assertAccess)
	if err != nil {
		return nil, err
	}
	name := path.Base(normalized)
	download, err := s.openDownload(ctx, access, release, helper.FileRequest{Operation: "download", Root: root.Path, Path: normalized},
		name, assertAccess)
	if err != nil {
		release(false)
		return nil, err
	}
	return download, nil
}

// openDownload starts a download request on a read-only helper from
// acquireLister; a folder's name gains .tar.
func (s *Service) openDownload(ctx context.Context, access *Access, release func(ok bool), request helper.FileRequest, name string,
	assertAccess func() error) (*Download, error) {
	request.Blocked = access.blocked
	execID, err := launch.CreateExec(ctx, s.Docker, access.container, "creating a download command",
		docker.ExecCreate{Cmd: helper.Command("file", request), AttachStdout: true, AttachStderr: true}, assertAccess)
	if err != nil {
		return nil, err
	}
	opening, cancel := context.WithTimeout(ctx, time.Minute)
	conn, err := s.Docker.StartExec(opening, execID)
	cancel()
	if err != nil {
		return nil, err
	}
	// The helper sends the opened file's type and size first. Until the
	// stream is handed over, revocation or a silent helper ends the wait.
	stderr := &launch.FirstBytes{Limit: 4096}
	stdout, writer := io.Pipe()
	demuxed := make(chan struct{})
	go func() { writer.CloseWithError(docker.Demux(conn, writer, stderr)); close(demuxed) }()
	stream := bufio.NewReaderSize(stdout, 64*1024)
	// A command that fails reports Docker's failure as Docker's, and only a
	// refusal blames the path.
	exit := func() (int, error) { return launch.FileExit(ctx, s.Docker, execID, stderr) }
	stopWaiting := context.AfterFunc(ctx, func() { conn.Close() })
	waiting := time.AfterFunc(time.Minute, func() { conn.Close() })
	line, err := stream.ReadSlice('\n')
	stopWaiting()
	waiting.Stop()
	var info struct {
		Type string `json:"type"`
		Size int64  `json:"size"`
	}
	if err != nil || json.Unmarshal(line, &info) != nil || (info.Type != "file" && info.Type != "directory") {
		conn.Close()
		stdout.Close()
		<-demuxed
		if _, err := exit(); err != nil {
			return nil, err
		}
		return nil, Error("UNSAFE_OR_CHANGED_FILE_PATH", 409)
	}
	if info.Type == "directory" {
		name += ".tar"
	}
	download := &Download{Name: name, Type: info.Type, Size: info.Size, reader: bufferedStream{stream, stdout}, conn: conn,
		exit: exit, release: release}
	download.timer = time.AfterFunc(30*time.Minute, func() { conn.Close() })
	// The started stream no longer follows ctx, so revoked access or a closed
	// request must end it explicitly.
	download.unwatch = context.AfterFunc(ctx, func() { conn.Close() })
	return download, nil
}

type bufferedStream struct {
	*bufio.Reader
	io.Closer
}

type PreviewKind string

const (
	PreviewText   PreviewKind = "text"
	PreviewLarge  PreviewKind = "large"
	PreviewBinary PreviewKind = "binary"
)

type Preview struct {
	Kind PreviewKind
	Text string
	Name string
	Size int64
	// Version identifies the previewed bytes for Save.
	Version string
	// BOM and CRLF record what the text drops or a browser rewrites, so a
	// save writes them back. Editable is false when the line endings are
	// mixed or include lone carriage returns, which a browser can't keep.
	BOM, CRLF, Editable bool
}

func parseVersion(value string) (helper.FileVersion, bool) {
	size, sum, ok := strings.Cut(value, "-")
	parsed, err := strconv.ParseInt(size, 10, 64)
	if !ok || err != nil || parsed < 0 || parsed > PreviewLimit || len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
		return helper.FileVersion{}, false
	}
	return helper.FileVersion{Size: parsed, SHA256: sum}, true
}

// ReadPreview reads at most PreviewLimit bytes. A file over the limit (even
// one that grew after listing) is "large"; NUL bytes or invalid UTF-8 make it
// "binary".
func ReadPreview(source io.Reader) (Preview, error) {
	data, err := io.ReadAll(io.LimitReader(source, PreviewLimit+1))
	if err != nil {
		return Preview{}, err
	}
	if len(data) > PreviewLimit {
		return Preview{Kind: PreviewLarge}, nil
	}
	if slices.Contains(data, 0) || !utf8.Valid(data) {
		return Preview{Kind: PreviewBinary}, nil
	}
	text := string(data)
	crlf := strings.Count(text, "\r\n")
	preview := Preview{Kind: PreviewText, Version: fmt.Sprintf("%d-%x", len(data), sha256.Sum256(data)),
		BOM: strings.HasPrefix(text, "\ufeff"), CRLF: crlf > 0,
		Editable: strings.Count(text, "\r") == crlf && (crlf == 0 || strings.Count(text, "\n") == crlf)}
	preview.Text = strings.TrimPrefix(text, "\ufeff")
	return preview, nil
}

// EditedContent turns text submitted from the editor back into the file's
// bytes: browsers submit every line break as CRLF, so breaks are rewritten
// in the file's own style and a leading BOM is restored.
func EditedContent(text string, crlf, bom bool) []byte {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if bom {
		text = "\ufeff" + text
	}
	return []byte(text)
}

// Preview opens a file for inline display without reading past the limit.
func (s *Service) Preview(ctx context.Context, target Target, rootID, relative string, assertAccess func() error) (*Preview, error) {
	download, err := s.OpenDownload(ctx, target, rootID, relative, assertAccess)
	if err != nil {
		return nil, err
	}
	defer download.Close()
	if download.Type != "file" {
		return nil, Error("UNSAFE_OR_CHANGED_FILE_PATH", 409)
	}
	preview := Preview{Kind: PreviewLarge}
	if download.Size <= PreviewLimit {
		if preview, err = ReadPreview(download); err != nil {
			return nil, err
		}
	}
	preview.Name, preview.Size = download.Name, download.Size
	return &preview, nil
}
