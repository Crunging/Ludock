// Package files exposes a server's data directories. Paths stay inside
// approved roots; host system paths are never offered.
package files

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/games"
	"github.com/Crunging/Ludock/internal/helper"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/self"
	"github.com/Crunging/Ludock/internal/textutil"
)

type Root struct {
	ID   string
	Name string
	Path string
}

func normalizedMountPath(value string) string {
	normalized := strings.TrimSuffix(path.Clean(value), "/")
	if normalized == "" {
		return "/"
	}
	return normalized
}

// Within reports whether value is root or inside it.
func Within(value, root string) bool { return helper.Within(value, root) }

var socketSuffix = regexp.MustCompile(`(?i)\.sock$`)

// SafeWritableDataMount reports a writable bind or volume that is not a
// system path or socket, and doesn't overlap one of Ludock's own mounts.
func SafeWritableDataMount(mount identity.Mount, own self.Info) bool {
	if !mount.Writable || (mount.Type != "bind" && mount.Type != "volume") || mount.Unresolved || !safeSubpath(mount.Subpath) {
		return false
	}
	destination := normalizedMountPath(mount.Destination)
	if !strings.HasPrefix(destination, "/") || textutil.Length(destination) > 512 ||
		strings.Contains(mount.Destination, "\x00") || SensitiveSystemPath(destination) || socketSuffix.MatchString(destination) {
		return false
	}
	if mount.Type == "bind" {
		source := path.Clean(mount.Source)
		if !strings.HasPrefix(source, "/") || strings.Contains(mount.Source, "\x00") ||
			SensitiveSystemPath(source) || socketSuffix.MatchString(source) {
			return false
		}
	}
	return !sharesOwnMount(mount, own)
}

// safeSubpath: helpers mount a volume's subpath again, so it must stay
// inside the volume as Docker resolves it.
func safeSubpath(subpath string) bool {
	return subpath == "" || (!path.IsAbs(subpath) && !strings.Contains(subpath, "\x00") && path.Clean(subpath) != "." &&
		!slices.Contains(strings.Split(path.Clean(subpath), "/"), ".."))
}

// sharesOwnMount: Ludock's data and backup folders hold password hashes and
// keys, so no game folder may overlap them. When Ludock is in a container
// whose mounts it can't read, any folder could.
func sharesOwnMount(mount identity.Mount, own self.Info) bool {
	switch own.Answer {
	case self.NotFound:
		return false
	case self.Found:
	default:
		return true
	}
	source := path.Clean(mount.Source)
	for _, other := range own.Mounts {
		if mount.Type == "volume" && other.Type == "volume" && mount.Name != "" && mount.Name == other.Name {
			return true
		}
		// A volume's source is its folder on the host, which a bind can reach
		// when Docker keeps volumes outside /var/lib/docker. The host's /
		// holds every volume, whatever source Docker reports for it.
		otherSource := path.Clean(other.Source)
		if otherSource == "/" || strings.HasPrefix(source, "/") && strings.HasPrefix(otherSource, "/") &&
			(Within(source, otherSource) || Within(otherSource, source)) {
			return true
		}
	}
	return false
}

var protectedPaths = []string{"/proc", "/sys", "/dev", "/run", "/var/run", "/var/lib/docker", "/var/lib/containerd",
	"/etc", "/boot", "/bin", "/sbin", "/lib", "/lib64", "/usr", "/root/.ssh", "/root/.aws", "/root/.docker"}

var broadPaths = []string{"/", "/home", "/root", "/srv", "/opt", "/mnt", "/media", "/Users"}

var extraSensitive atomic.Pointer[[]string]

// SetSensitivePaths adds configured protected paths (absolute, cleaned).
// Startup sets them once.
func SetSensitivePaths(paths []string) {
	paths = slices.Clone(paths)
	extraSensitive.Store(&paths)
}

// SensitiveSystemPath reports a host or container system path, a broad
// parent directory, or a configured sensitive path.
func SensitiveSystemPath(value string) bool {
	roots := slices.Clone(protectedPaths)
	if extra := extraSensitive.Load(); extra != nil {
		roots = append(roots, *extra...)
	}
	if slices.Contains(broadPaths, value) {
		return true
	}
	for _, root := range roots {
		if Within(value, root) || Within(root, value) {
			return true
		}
	}
	return false
}

// Roots lists up to eight browsable data roots. ludock.files may name them;
// otherwise every safe writable mount is a root, except the game's own
// server files. The deepest actual mount
// owns each path, so a label cannot bypass a read-only or sensitive nested
// mount by naming its parent.
func Roots(gameType string, labels map[string]string, mounts []identity.Mount, own self.Info) []Root {
	roots, _ := DataRoots(gameType, labels, mounts, own)
	return roots
}

// DataRoots keeps valid folders browsable even when a backup would be incomplete.
func DataRoots(gameType string, labels map[string]string, mounts []identity.Mount, own self.Info) ([]Root, *apperr.Error) {
	var candidates []string
	configured, explicit := labels[games.LabelFiles]
	if explicit {
		for _, value := range strings.Split(configured, ",") {
			candidates = append(candidates, strings.TrimSpace(value))
		}
	} else {
		var serverFiles, saves []string
		if integration := games.Lookup(gameType); integration != nil {
			serverFiles, saves = integration.ServerFiles, integration.Saves
		}
		for _, mount := range mounts {
			destination := normalizedMountPath(mount.Destination)
			if !SafeWritableDataMount(mount, own) {
				continue
			}
			if !slices.Contains(serverFiles, destination) {
				candidates = append(candidates, mount.Destination)
				continue
			}
			for _, save := range saves {
				if Within(save, destination) {
					candidates = append(candidates, save)
				}
			}
		}
	}
	var paths []string
	var problem *apperr.Error
	reject := func() {
		if explicit {
			problem = apperr.New("INVALID_BACKUP_FOLDER", 409, "Ludock can’t include every folder in ludock.files. Check that each path is inside a safe, writable mount in the container.")
		}
	}
	for _, value := range candidates {
		if value == "" {
			continue
		}
		if !strings.HasPrefix(value, "/") || strings.Contains(value, "\x00") || slices.Contains(strings.Split(value, "/"), "..") {
			reject()
			continue
		}
		normalized := strings.TrimSuffix(path.Clean(value), "/")
		if normalized == "" || textutil.Length(normalized) > 512 || SensitiveSystemPath(normalized) {
			reject()
			continue
		}
		if slices.Contains(paths, normalized) {
			continue
		}
		if owner, ok := RootMount(normalized, mounts); !ok || !SafeWritableDataMount(owner, own) {
			reject()
			continue
		}
		paths = append(paths, normalized)
	}
	var roots []Root
	for _, candidate := range paths {
		nested := false
		for _, other := range paths {
			if other != candidate && Within(candidate, other) {
				nested = true
			}
		}
		if len(roots) >= 8 && !nested {
			problem = apperr.New("TOO_MANY_BACKUP_FOLDERS", 409, "Ludock found more than eight data folders. Set ludock.files to the folders you need to back up, up to eight.")
			break
		}
		if nested {
			continue
		}
		roots = append(roots, Root{ID: RootID(candidate), Name: rootName(gameType, candidate), Path: candidate})
	}
	return roots, problem
}

// HoldsMount reports a Docker mount inside rootPath, which a backup can't
// take as one folder.
func HoldsMount(rootPath string, mounts []identity.Mount) bool {
	return slices.ContainsFunc(mounts, func(mount identity.Mount) bool {
		return mount.Destination != rootPath && Within(mount.Destination, rootPath)
	})
}

// RootMount is the deepest mount that holds rootPath.
func RootMount(rootPath string, mounts []identity.Mount) (identity.Mount, bool) {
	if owner := OwnerMount(rootPath, mounts); owner != nil {
		return *owner, true
	}
	return identity.Mount{}, false
}

// RootID derives a root's ID from its container path, so an ID kept by a
// page or a backup can only ever name the folder it was given for.
func RootID(rootPath string) string {
	sum := sha256.Sum256([]byte(rootPath))
	return "root-" + hex.EncodeToString(sum[:6])
}

func rootName(gameType, rootPath string) string {
	switch {
	case strings.EqualFold(gameType, "minecraft") && rootPath == "/data":
		return "Minecraft data"
	case strings.EqualFold(gameType, "valheim") && rootPath == "/config":
		return "Valheim config"
	case strings.EqualFold(gameType, "terraria") && rootPath == "/root/.local/share/Terraria/Worlds":
		return "Terraria worlds"
	case strings.EqualFold(gameType, "palworld") && rootPath == "/palworld/Pal/Saved":
		return "Palworld saves"
	}
	if base := path.Base(rootPath); base != "/" && base != "." {
		return base
	}
	return rootPath
}
