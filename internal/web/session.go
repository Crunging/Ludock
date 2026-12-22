package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/logging"
)

const formLimit = 64 * 1024

var formDeadline = 30 * time.Second // Tests shorten this alongside bodyDeadline.

type Request struct {
	Principal *auth.Principal
	Client    auth.Client
	CSRF      string
	// Told is the events hub's mark from before the request read anything.
	Told uint64
}

func (r *Request) User() *db.SessionUser { return &r.Principal.User }

type contextKey struct{}

// CSRFToken binds a form token to the session. The session token is
// HttpOnly and secret, so another site cannot compute it.
func CSRFToken(sessionToken string) string {
	sum := sha256.Sum256([]byte("ludock:csrf:v1:" + sessionToken))
	return hex.EncodeToString(sum[:])
}

// maskCSRF hides the token under a fresh random pad for each page. Pages are
// compressed, and a token that changed with every response can't be guessed
// from compressed sizes (BREACH).
func maskCSRF(token string) string {
	raw, err := hex.DecodeString(token)
	if err != nil {
		return token
	}
	masked := make([]byte, 2*len(raw))
	rand.Read(masked[:len(raw)])
	for index, value := range raw {
		masked[len(raw)+index] = masked[index] ^ value
	}
	return hex.EncodeToString(masked)
}

func csrfMatches(sent, token string) bool {
	if masked, err := hex.DecodeString(sent); err == nil && len(masked) == len(token) {
		half := len(masked) / 2
		for index := range half {
			masked[half+index] ^= masked[index]
		}
		sent = hex.EncodeToString(masked[half:])
	}
	return subtle.ConstantTimeCompare([]byte(sent), []byte(token)) == 1
}

func (s *Server) client(r *http.Request) auth.Client {
	return auth.Client{IP: s.ClientIP.Request(r), UserAgent: r.Header.Get("User-Agent")}
}

func (s *Server) principal(r *http.Request) (*auth.Principal, error) {
	return s.Auth.Session(r.Context(), auth.SessionToken(r))
}

// Multipart parsing can spill to disk. Upload handlers stream raw bodies
// with their own limits.
func readForm(w http.ResponseWriter, r *http.Request) error {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	apiForm := isAPI(r) && r.Method == http.MethodPost && r.ContentLength != 0
	if strings.HasPrefix(kind, "multipart/") || (apiForm && kind != "application/x-www-form-urlencoded") {
		return apperr.New("UNSUPPORTED_MEDIA_TYPE", 415, "Forms must be sent URL-encoded")
	}
	if kind == "application/octet-stream" {
		return nil
	}
	controller := http.NewResponseController(w)
	if r.ContentLength != 0 {
		controller.SetReadDeadline(time.Now().Add(formDeadline))
	}
	r.Body = http.MaxBytesReader(w, r.Body, formLimit)
	if err := r.ParseForm(); err != nil {
		// Keep the deadline while Go drains the body before answering.
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return apperr.New("BODY_TOO_LARGE", 413, "Request body exceeds 64 KiB")
		}
		return apperr.New("INVALID_REQUEST", 400, "Invalid request")
	}
	// Only a URL-encoded body is read to its end, after which a passing
	// deadline would cancel the request.
	if r.ContentLength != 0 && kind == "application/x-www-form-urlencoded" {
		controller.SetReadDeadline(time.Time{})
	}
	return nil
}

func (s *Server) loginRedirect(w http.ResponseWriter, r *http.Request) {
	if isAPI(r) {
		apiFailure(w, apperr.New("AUTH_REQUIRED", 401, "Sign in to Ludock."))
		return
	}
	if r.Header.Get("Upgrade") != "" {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}
	if isHTMX(r) {
		// A fragment's own address isn't a page, so go back to the one that asked.
		target := "/login"
		if page, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil && page.Path != "" {
			target = "/login?next=" + url.QueryEscape(safeNext(page.RequestURI()))
		}
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}
	next := r.URL.Path
	if r.URL.RawQuery != "" {
		next += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusSeeOther)
}

// Recheck the session after reading the body. The user may have
// signed out or lost access while the form was arriving.
func (s *Server) authed(handler func(http.ResponseWriter, *http.Request, *Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.principal(r)
		if err != nil {
			s.fail(w, r, nil, err)
			return
		}
		if principal == nil {
			s.loginRedirect(w, r)
			return
		}
		if !safeMethod(r.Method) {
			if err := readForm(w, r); err != nil {
				s.fail(w, r, nil, err)
				return
			}
			token := r.Header.Get(api.CSRFHeader)
			if token == "" {
				token = r.PostFormValue("_csrf")
			}
			if !csrfMatches(token, CSRFToken(principal.Token)) {
				if isAPI(r) {
					apiFailure(w, apperr.New("INVALID_CSRF", 403, "Invalid session token. Sign in again."))
					return
				}
				http.Error(w, "Cross-site request rejected", http.StatusForbidden)
				return
			}
			if principal, err = s.principal(r); err != nil || principal == nil {
				s.loginRedirect(w, r)
				return
			}
		}
		request := &Request{Principal: principal, Client: s.client(r), CSRF: CSRFToken(principal.Token), Told: s.App.Events.Told()}
		handler(w, r.WithContext(context.WithValue(r.Context(), contextKey{}, request)), request)
	}
}

func (s *Server) admin(handler func(http.ResponseWriter, *http.Request, *Request)) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request, request *Request) {
		if err := auth.RequireAdmin(request.Principal); err != nil {
			if r.Method == http.MethodGet && !isHTMX(r) && !isAPI(r) {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			s.fail(w, r, request, err)
			return
		}
		handler(w, r, request)
	})
}

func (s *Server) recheckAdmin(ctx context.Context, request *Request) error {
	current, err := s.App.Auth.Recheck(ctx, request.Principal)
	if err != nil {
		return err
	}
	return auth.RequireAdmin(current)
}

func (s *Server) audit(r *http.Request, request *Request, action, serverID string, details map[string]any) {
	entry := db.AuditEntry{UserID: request.User().ID, Action: action, TargetType: "settings", Details: details, IPAddress: request.Client.IP}
	if serverID != "" {
		entry.TargetType, entry.TargetID = "server", serverID
	}
	if details == nil {
		entry.Details = nil
	}
	// The action already happened, even if the client disconnected.
	if err := s.App.DB.WriteAudit(context.WithoutCancel(r.Context()), nil, entry); err != nil {
		log.Error("Could not write an audit entry", logging.F("action", action))
	}
}
