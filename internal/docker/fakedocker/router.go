package fakedocker

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/Crunging/Ludock/internal/docker"
)

var (
	versioned    = regexp.MustCompile(`^/v1\.\d+(/.*)$`)
	container    = regexp.MustCompile(`^/containers/([^/]+)(/[a-z]+)?$`)
	execPath     = regexp.MustCompile(`^/exec/([^/]+)/(start|json)$`)
	volume       = regexp.MustCompile(`^/volumes/([^/]+)$`)
	image        = regexp.MustCompile(`^/images/(.+)/json$`)
	imageTag     = regexp.MustCompile(`^/images/(.+)/tag$`)
	distribution = regexp.MustCompile(`^/distribution/(.+)/json$`)
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int) {
	writeJSON(w, status, map[string]string{"message": "fake docker error"})
}

func (e *Engine) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if strings.HasPrefix(path, "/fake/") {
		e.control(w, r)
		return
	}
	e.mu.Lock()
	e.Requests = append(e.Requests, r.Method+" "+r.URL.Path)
	injected, hang, intercept := e.faultLocked(r.Method+" "+r.URL.Path), e.Hang, e.Intercept
	e.mu.Unlock()
	if intercept != nil {
		if status := intercept(r); status != 0 {
			fail(w, status)
			return
		}
	}
	if hang != nil && hang(r.Method+" "+r.URL.Path) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		return
	}
	if injected != nil && injected.stall {
		<-r.Context().Done()
		return
	}
	if injected != nil && injected.status != 0 {
		fail(w, injected.status)
		return
	}
	switch path {
	case "/_ping":
		w.Write([]byte("OK"))
		return
	case "/version":
		writeJSON(w, 200, map[string]string{"ApiVersion": e.APIVersion, "MinAPIVersion": e.MinAPIVersion})
		return
	}
	match := versioned.FindStringSubmatch(path)
	if match == nil {
		fail(w, 404)
		return
	}
	path = match[1]
	switch {
	case path == "/containers/json" && r.Method == "GET":
		e.list(w, r)
	case path == "/containers/create" && r.Method == "POST":
		e.create(w, r)
	case path == "/events":
		e.streamEvents(w, r)
	case path == "/volumes" && r.Method == "GET":
		e.mu.Lock()
		volumes := []docker.VolumeInspect{}
		for _, info := range e.volumes {
			volumes = append(volumes, info)
		}
		e.mu.Unlock()
		writeJSON(w, 200, map[string]any{"Volumes": volumes})
	case path == "/volumes/create" && r.Method == "POST":
		var body struct{ Name string }
		json.NewDecoder(r.Body).Decode(&body)
		writeJSON(w, 201, e.addVolume(body.Name))
	case path == "/images/create" && r.Method == "POST":
		e.pull(w, r)
	case path == "/commit" && r.Method == "POST":
		e.commit(w, r)
	case container.MatchString(path):
		parts := container.FindStringSubmatch(path)
		e.containerRequest(w, r, parts[1], parts[2])
	case execPath.MatchString(path):
		parts := execPath.FindStringSubmatch(path)
		e.execRequest(w, r, parts[1], parts[2])
	case volume.MatchString(path):
		name := volume.FindStringSubmatch(path)[1]
		e.mu.Lock()
		info, ok := e.volumes[name]
		if ok && r.Method == "DELETE" {
			if e.volumeUsedLocked(name) {
				e.mu.Unlock()
				fail(w, 409)
				return
			}
			delete(e.volumes, name)
		}
		e.mu.Unlock()
		if !ok {
			fail(w, 404)
		} else if r.Method == "DELETE" {
			w.WriteHeader(204)
		} else {
			writeJSON(w, 200, info)
		}
	case imageTag.MatchString(path) && r.Method == "POST":
		reference, query := imageTag.FindStringSubmatch(path)[1], r.URL.Query()
		e.mu.Lock()
		id, ok := e.images[reference]
		if ok {
			e.images[query.Get("repo")+":"+query.Get("tag")] = id
		}
		e.mu.Unlock()
		if !ok {
			fail(w, 404)
		} else {
			w.WriteHeader(201)
		}
	case image.MatchString(path):
		e.inspectImage(w, r, image.FindStringSubmatch(path)[1])
	case distribution.MatchString(path):
		reference := distribution.FindStringSubmatch(path)[1]
		e.mu.Lock()
		e.RegistryAuth = append(e.RegistryAuth, r.Header.Get("X-Registry-Auth"))
		status, id := e.registryFail[reference], e.registry[reference]
		digest := e.digestLocked(reference, id)
		platforms := e.platformsLocked(id)
		e.mu.Unlock()
		if status == 0 && id == "" {
			status = 404
		}
		if status != 0 {
			fail(w, status)
			return
		}
		writeJSON(w, 200, map[string]any{
			"Descriptor": map[string]any{"mediaType": "application/vnd.oci.image.index.v1+json", "digest": digest},
			"Platforms":  platforms})
	default:
		fail(w, 404)
	}
}

// Frame encodes one multiplexed stream frame.
func Frame(channel byte, data []byte) []byte {
	frame := make([]byte, 8+len(data))
	frame[0] = channel
	binary.BigEndian.PutUint32(frame[4:], uint32(len(data)))
	copy(frame[8:], data)
	return frame
}
