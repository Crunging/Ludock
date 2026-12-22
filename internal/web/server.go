// Package web serves Ludock's pages, fragments, and streams.
package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Crunging/Ludock/internal/app"
	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/logging"
)

var log = logging.New("http")

type HealthCheck func(ctx context.Context) error

type Server struct {
	App      *app.App
	DB       *db.DB
	Auth     *auth.Service
	ClientIP *auth.ClientIP
	// Docker checks the Docker connection for /api/v1/health.
	Docker HealthCheck
	// Version is this build's version, shown on the System page.
	Version string

	mux      *http.ServeMux
	healthMu sync.Mutex
	healthAt time.Time
	healthy  bool
	sockets  sockets

	streamsMu sync.Mutex
	// streamsClosed closes when shutdown begins, ending every event stream.
	streamsClosed chan struct{}
	// openStreams counts event streams per user and per session.
	openStreams streamCounts
}

func (s *Server) Handler() http.Handler {
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /api/v1/health", s.health)
	s.mux.HandleFunc("GET /api/v1/setup", s.setupStatus)
	s.mux.HandleFunc("GET /assets/", serveAsset)
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.endpoint("POST /login", s.login)
	s.endpoint("POST /login/code", s.loginCode)
	s.endpoint("POST /setup", s.setup)
	s.mux.HandleFunc("GET /link/{token}", s.openLink)
	s.mux.HandleFunc("GET /link", s.linkPage)
	s.endpoint("POST /link", s.useLink)
	s.endpoint("POST /logout", s.authed(s.logout))
	if s.App != nil {
		s.routes()
		// A mistyped or stale address gets a page with the navigation, not bare text.
		s.mux.HandleFunc("GET /", s.authed(func(w http.ResponseWriter, r *http.Request, request *Request) {
			s.fail(w, r, request, apperr.New("NOT_FOUND", http.StatusNotFound, "There’s no page at this address. The link may be old or mistyped."))
		}))
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if isAPI(r) {
			apiFailure(w, apperr.New("NOT_FOUND", 404, "Unknown endpoint."))
			return
		}
		http.Error(w, "Not found", http.StatusNotFound)
	})
	return s.policy(compressPages(tagFragments(s.mux)))
}

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"

func requestID() string {
	var raw [16]byte
	rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(data)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush lets streamed responses (SSE) pass through the recorder.
func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// loggedPath is the request path for logs, with a link's token left out.
func loggedPath(r *http.Request) string {
	if strings.Contains(r.URL.Path, "/link/") {
		return "/link/{token}"
	}
	return r.URL.Path
}

// causeFields describe an unexpected error without its message.
func causeFields(err error) []logging.Field { return logging.Cause(err, docker.StatusCode(err)) }

// bodyDeadline bounds reading a request body unless its handler sets
// another deadline; tests shorten it.
var bodyDeadline = 60 * time.Second

func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// policy applies headers and cross-origin rules to every request.
func (s *Server) policy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		if r.ContentLength != 0 {
			// Go reads what a handler leaves of a body before it answers, with
			// no deadline of its own.
			http.NewResponseController(w).SetReadDeadline(started.Add(bodyDeadline))
		}
		id := requestID()
		header := w.Header()
		header.Set("X-Request-ID", id)
		header.Set("X-Content-Type-Options", "nosniff")
		// same-origin, not no-referrer: Chrome sends "Origin: null" on form posts
		// under no-referrer, which the cross-origin check must reject.
		header.Set("Referrer-Policy", "same-origin")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		header.Set("Origin-Agent-Cluster", "?1")
		header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		header.Set("Content-Security-Policy", contentSecurityPolicy)
		if r.Header.Get("Sec-Fetch-Dest") == "document" {
			// Chromium starts loading a page when the pointer goes down on its
			// link. It needs HTTPS or localhost for this, as for the header above.
			header.Set("Speculation-Rules", `"/assets/speculation.json?v=`+versionOf("speculation.json")+`"`)
		}
		if !strings.HasPrefix(r.URL.Path, "/assets/") || r.URL.Query().Get("v") == "" {
			// Pages and fragments carry account and server data.
			header.Set("Cache-Control", "no-store")
		}
		if auth.IsExternalHTTPS(r) {
			header.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		recorder := &statusRecorder{ResponseWriter: w}
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				log.Error("Unhandled request error", logging.F("requestId", id), logging.F("method", r.Method),
					logging.F("path", loggedPath(r)), logging.F("panicType", fmt.Sprintf("%T", recovered)))
				if recorder.status == 0 {
					if isAPI(r) {
						apiFailure(recorder, errInternal)
					} else {
						http.Error(recorder, "Internal server error", http.StatusInternalServerError)
					}
				}
			}
			log.Debug("HTTP request completed", logging.F("requestId", id), logging.F("method", r.Method),
				logging.F("path", loggedPath(r)), logging.F("status", recorder.status),
				logging.F("durationMs", time.Since(started).Milliseconds()), logging.F("remoteAddress", s.ClientIP.Request(r)))
		}()
		if !safeMethod(r.Method) && (r.Header.Get("Sec-Fetch-Site") == "cross-site" ||
			((isAPI(r) || r.Header.Get("Origin") != "") && !auth.IsSameOrigin(r))) {
			if isAPI(r) {
				apiFailure(recorder, apperr.New("INVALID_ORIGIN", 403, "A matching Origin header is required."))
				return
			}
			http.Error(recorder, "Cross-origin request rejected", http.StatusForbidden)
			return
		}
		next.ServeHTTP(recorder, r)
	})
}

// health caches its probe for five seconds so monitoring cannot hammer
// Docker.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	s.healthMu.Lock()
	if s.healthAt.IsZero() || time.Since(s.healthAt) >= 5*time.Second {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		healthy := s.DB.Check(ctx) == nil && (s.Docker == nil || s.Docker(ctx) == nil)
		cancel()
		s.healthAt, s.healthy = time.Now(), healthy
	}
	healthy := s.healthy
	s.healthMu.Unlock()
	if healthy {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "docker": "connected", "database": "connected"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "degraded"})
}
