package fakedocker

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"runtime"
	"slices"
	"strings"

	"github.com/Crunging/Ludock/internal/docker"
)

func (e *Engine) AddImage(reference string) {
	e.mu.Lock()
	e.recordPullLocked(reference, "sha256:"+strings.Repeat("2", 64), nativePlatform)
	e.mu.Unlock()
}

// SetImageConfig sets the container defaults of an image ID, as its
// Dockerfile would.
func (e *Engine) SetImageConfig(id string, config map[string]any) {
	e.mu.Lock()
	e.imageConfigs[id] = config
	e.mu.Unlock()
}

// SetVariantConfig sets the container defaults of one platform variant of
// an image ID, which inspection returns when asked for that platform.
func (e *Engine) SetVariantConfig(id string, platform docker.Platform, config map[string]any) {
	e.mu.Lock()
	e.setVariantLocked(id, platform, config)
	e.mu.Unlock()
}

func (e *Engine) setVariantLocked(id string, platform docker.Platform, config map[string]any) {
	if e.variants[id] == nil {
		e.variants[id] = map[docker.Platform]map[string]any{}
	}
	e.variants[id][platformKey(platform)] = config
}

// ManifestDigest is the registry digest the fake gives image ID id.
func ManifestDigest(id string) string {
	sum := sha256.Sum256([]byte("manifest " + id))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PublishImage points reference's tag in the fake registry at image ID id,
// which pulling it then yields. The new image keeps the defaults of the one
// the tag held.
func (e *Engine) PublishImage(reference, id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.imageConfigs[id]; !ok {
		if config, ok := e.imageConfigs[e.registry[reference]]; ok {
			e.imageConfigs[id] = config
		}
	}
	e.registry[reference] = id
	if _, pin, pinned := strings.Cut(reference, "@"); pinned {
		e.digests[id] = pin
	}
}

// FailRegistry makes registry lookups of reference fail with status, or
// succeed again with 0.
func (e *Engine) FailRegistry(reference string, status int) {
	e.mu.Lock()
	e.registryFail[reference] = status
	e.mu.Unlock()
}

func (e *Engine) recordPullLocked(ref, id string, platform docker.Platform) {
	e.rememberPlatformLocked(id, platform)
	if _, pin, ok := strings.Cut(ref, "@"); ok {
		e.digests[id] = pin
	}
	qualified := repositoryOf(ref) + "@" + e.digestLocked(ref, id)
	if !slices.Contains(e.repoDigests[id], qualified) {
		e.repoDigests[id] = append(e.repoDigests[id], qualified)
	}
	e.images[ref], e.images[id], e.images[qualified] = id, id, id
	if e.registry[ref] == "" {
		e.registry[ref] = id
	}
	e.registry[qualified] = id
}

func (e *Engine) seedImageLocked(ref, id string) {
	if ref != "" && !strings.HasPrefix(ref, "sha256:") {
		local := e.images[ref]
		e.recordPullLocked(ref, id, nativePlatform)
		if local != "" {
			e.images[ref] = local
		}
	} else {
		e.images[id] = id
		e.rememberPlatformLocked(id, nativePlatform)
	}
}

func repositoryOf(ref string) string {
	repo, _, _ := strings.Cut(ref, "@")
	if colon := strings.LastIndex(repo, ":"); colon > strings.LastIndex(repo, "/") {
		return repo[:colon]
	}
	return repo
}

func (e *Engine) digestLocked(ref, id string) string {
	if _, pin, ok := strings.Cut(ref, "@"); ok {
		return pin
	}
	if pin := e.digests[id]; pin != "" {
		return pin
	}
	return ManifestDigest(id)
}

func (e *Engine) pull(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("fromImage")
	e.mu.Lock()
	hook := e.OnPull
	e.mu.Unlock()
	if hook != nil {
		hook(ref)
	}
	e.mu.Lock()
	id := e.registry[ref]
	if status := e.registryFail[ref]; status != 0 || id == "" {
		e.mu.Unlock()
		if status == 0 {
			status = 404
		}
		fail(w, status)
		return
	}
	platform := parsePlatform(r.URL.Query().Get("platform"))
	if !slices.ContainsFunc(e.platformsLocked(id), func(p docker.Platform) bool { return platformKey(p) == platformKey(platform) }) {
		e.mu.Unlock()
		fail(w, 404)
		return
	}
	digest := e.digestLocked(ref, id)
	e.recordPullLocked(ref, id, platform)
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	progress := json.NewEncoder(w)
	progress.Encode(map[string]string{"status": "Pulled"})
	progress.Encode(map[string]string{"status": "Digest: " + digest})
}

var nativePlatform = docker.Platform{OS: "linux", Architecture: runtime.GOARCH}

func parsePlatform(raw string) docker.Platform {
	if raw == "" {
		return nativePlatform
	}
	parts := strings.SplitN(raw, "/", 3)
	p := docker.Platform{OS: parts[0]}
	if len(parts) >= 2 {
		p.Architecture = parts[1]
	}
	if len(parts) == 3 {
		p.Variant = parts[2]
	}
	return p
}

func (e *Engine) platformsLocked(id string) []docker.Platform {
	platforms := []docker.Platform{{OS: "linux", Architecture: "amd64"}, {OS: "linux", Architecture: "arm64"}}
	for p := range e.variants[id] {
		if !slices.Contains(platforms, p) {
			platforms = append(platforms, p)
		}
	}
	if !slices.Contains(platforms, nativePlatform) {
		platforms = append(platforms, nativePlatform)
	}
	return platforms
}

// An arm64 image with no variant is ARMv8.
func platformKey(p docker.Platform) docker.Platform {
	if p.Architecture == "arm64" && p.Variant == "v8" {
		p.Variant = ""
	}
	return p
}

func (e *Engine) rememberPlatformLocked(id string, platform docker.Platform) {
	if _, available := e.variants[id][platformKey(platform)]; !available {
		e.setVariantLocked(id, platform, nil)
	}
}

func (e *Engine) defaultPlatformLocked(id string) docker.Platform {
	if _, ok := e.configLocked(id, nativePlatform); ok {
		return nativePlatform
	}
	for _, p := range e.platformsLocked(id) {
		if _, ok := e.configLocked(id, p); ok {
			return p
		}
	}
	return nativePlatform
}

func (e *Engine) configLocked(id string, p docker.Platform) (map[string]any, bool) {
	config, available := e.variants[id][platformKey(p)]
	if config == nil {
		config = e.imageConfigs[id]
	}
	return config, available
}

func descriptor(id string, platform docker.Platform) *docker.ManifestDescriptor {
	return &docker.ManifestDescriptor{Digest: ManifestDigest(id + " " + platform.OS + "/" + platform.Architecture + "/" + platformKey(platform).Variant), Platform: &platform}
}

func (e *Engine) inspectImage(w http.ResponseWriter, r *http.Request, reference string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, ok := e.images[reference]
	if !ok {
		fail(w, 404)
		return
	}
	platform := e.defaultPlatformLocked(id)
	if requested := r.URL.Query().Get("platform"); requested != "" {
		if json.Unmarshal([]byte(requested), &platform) != nil {
			fail(w, 400)
			return
		}
	}
	config, ok := e.configLocked(id, platform)
	if !ok {
		fail(w, 404)
		return
	}
	answer := map[string]any{"Id": id, "Config": config, "RepoDigests": e.repoDigests[id], "Os": platform.OS, "Architecture": platform.Architecture, "Variant": platform.Variant}
	if r.URL.Query().Get("manifests") == "1" {
		manifest := func(p docker.Platform) map[string]any {
			_, local := e.configLocked(id, p)
			return map[string]any{"ID": descriptor(id, p).Digest, "Kind": "image", "Available": local, "ImageData": map[string]any{"Platform": p}}
		}
		var manifests []map[string]any
		platforms := []docker.Platform{platform}
		if len(e.repoDigests[id]) > 0 {
			platforms = e.platformsLocked(id)
		}
		for _, p := range platforms {
			manifests = append(manifests, manifest(p))
		}
		answer["Manifests"] = manifests
	}
	writeJSON(w, 200, answer)
}

func (e *Engine) commit(w http.ResponseWriter, r *http.Request) {
	var config map[string]any
	if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
		fail(w, 400)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	q := r.URL.Query()
	c := e.find(q.Get("container"))
	if c == nil {
		fail(w, 404)
		return
	}
	id := "sha256:" + newID()
	e.images[id] = id
	e.rememberPlatformLocked(id, parsePlatform(c.Platform))
	e.images[q.Get("repo")+":"+cmp.Or(q.Get("tag"), "latest")] = id
	e.imageConfigs[id] = mergeDefaults(config, c.inspection()["Config"].(map[string]any))
	e.emitLocked("commit", c.ID)
	writeJSON(w, 201, map[string]string{"Id": id})
}
