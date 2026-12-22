package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/docker"
	"github.com/Crunging/Ludock/internal/logging"
	"github.com/Crunging/Ludock/internal/web/views"
)

func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// htmx sends the source and target as "tag#id".
func htmxSource(r *http.Request) string { return elementID(r.Header.Get("HX-Source")) }

func htmxTarget(r *http.Request) string { return elementID(r.Header.Get("HX-Target")) }

func elementID(identifier string) string {
	_, id, _ := strings.Cut(identifier, "#")
	return id
}

func (s *Server) page(r *http.Request, request *Request, title string) views.Page {
	role := "Member"
	if request.Principal.User.Role == db.RoleAdmin {
		role = "Administrator"
	}
	return views.Page{Title: title, CSRF: maskCSRF(request.CSRF), Username: request.Principal.User.Username,
		Admin: request.Principal.User.Role == db.RoleAdmin, RoleName: role, Path: r.URL.Path,
		Told: strconv.FormatUint(request.Told, 10)}
}

func html(w http.ResponseWriter) { w.Header().Set("Content-Type", "text/html; charset=utf-8") }

func render(w http.ResponseWriter, r *http.Request, status int, components ...templ.Component) {
	html(w)
	w.WriteHeader(status)
	for _, component := range components {
		component.Render(r.Context(), w)
	}
}

// The user may have lost admin access while the page was being built.
func (s *Server) renderAdmin(w http.ResponseWriter, r *http.Request, request *Request, status int, components ...templ.Component) {
	if err := s.recheckAdmin(r.Context(), request); err != nil {
		s.fail(w, r, request, err)
		return
	}
	render(w, r, status, components...)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, request *Request, err error) {
	if _, ok := apperr.As(err); !ok && errors.Is(err, context.Canceled) {
		return
	}
	public := publicError(err, logging.F("method", r.Method), logging.F("path", loggedPath(r)))
	if isAPI(r) {
		apiFailure(w, public)
		return
	}
	retryAfter(w, public)
	if public.Status == http.StatusUnauthorized {
		s.loginRedirect(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if isHTMX(r) || request == nil {
		w.WriteHeader(public.Status)
		views.Alert("error", public.Message).Render(r.Context(), w)
		return
	}
	title, tab, message := "Something went wrong", "Error", public.Message
	switch public.Code {
	case "NOT_FOUND":
		title, tab = "Not found", "Not found"
	case "SERVER_NOT_FOUND":
		// Someone else's server reads the same as one that never existed.
		title, tab = "Server not found", "Server not found"
		message = "It may have been removed from Ludock or moved to another entry."
		if request.User().Role != db.RoleAdmin {
			message = "It may have been removed, or it isn’t shared with you. Ask an administrator if you still need it."
		}
	case "ACCESS_ENDED":
		title, tab = "Sharing ended", "Sharing ended"
	case "SERVER_PAUSED":
		title, tab = "Server paused", "Server paused"
	case "LUDOCK_UPDATING":
		title, tab = "Ludock is updating", "Ludock is updating"
	}
	w.WriteHeader(public.Status)
	views.ErrorPage(s.page(r, request, tab), title, message).Render(r.Context(), w)
}

func publicError(err error, fields ...logging.Field) *apperr.Error {
	if public, ok := apperr.As(err); ok {
		return public
	}
	if !errors.Is(err, context.Canceled) {
		log.Error("Unhandled request error", append(fields, causeFields(err)...)...)
	}
	if docker.Unavailable(err) {
		return dockerUnavailable
	}
	return errInternal
}

// dockerProblem is why Docker can't be used when the engine answers but shares
// no API version with Ludock, or "" when it just can't be reached.
func (s *Server) dockerProblem() string {
	if err := s.App.Docker.Incompatible(); err != nil {
		return err.Error()
	}
	return ""
}

func publicMessage(err error) string { return publicError(err).Message }

var (
	dockerUnavailable = apperr.New("DOCKER_UNAVAILABLE", http.StatusServiceUnavailable, "Ludock can’t reach Docker right now. Try again once it can.")
	errInternal       = apperr.New("INTERNAL", 500, "Ludock couldn’t do that. Its log has the details.")
)

func retryAfter(w http.ResponseWriter, public *apperr.Error) {
	if public.RetryAfterMs > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(max(1, (public.RetryAfterMs+999)/1000), 10))
	}
}
