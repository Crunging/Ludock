package web

import (
	"errors"
	"net/http"
	"strings"
	"unicode"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/web/views"
)

const sessionMaxAge = 7 * 24 * 60 * 60

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	if isAPI(r) {
		w.Header().Set(api.CSRFHeader, CSRFToken(token))
	}
	setCookie(w, r, auth.SessionCookie, "/", token, sessionMaxAge, http.SameSiteStrictMode)
}

func setChallengeCookie(w http.ResponseWriter, r *http.Request, token string) {
	setCookie(w, r, auth.ChallengeCookie, "/login", token, auth.ChallengeTTLMs/1000, http.SameSiteStrictMode)
}

func clearChallengeCookie(w http.ResponseWriter, r *http.Request) {
	setCookie(w, r, auth.ChallengeCookie, "/login", "", -1, http.SameSiteStrictMode)
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	setCookie(w, r, auth.SessionCookie, "/", "", -1, http.SameSiteStrictMode)
}

// setCookie sets an HTTP-only cookie, secure behind external HTTPS. A
// negative maxAge removes it.
func setCookie(w http.ResponseWriter, r *http.Request, name, path, value string, maxAge int, site http.SameSite) {
	if path != "/" && isAPI(r) {
		path = api.Prefix + path
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge, HttpOnly: true, SameSite: site,
		Secure: auth.IsExternalHTTPS(r)})
}

// safeNext keeps redirects on this site. Browsers drop tabs and newlines from
// URLs, so "/\t/evil.example" would leave it; control characters are refused.
func safeNext(next string) string {
	if len(next) == 0 || next[0] != '/' {
		return "/"
	}
	// "//host" and "/\host" leave the site. The backslash case is also refused
	// below; this explicit form is the one CodeQL recognizes.
	if len(next) > 1 && (next[1] == '/' || next[1] == '\\') {
		return "/"
	}
	if strings.ContainsRune(next, '\\') || strings.ContainsFunc(next, unicode.IsControl) || strings.HasPrefix(next, "/login") {
		return "/"
	}
	return next
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if principal, _ := s.principal(r); principal != nil {
		http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	state, err := s.Auth.SetupState(r.Context())
	if err != nil {
		s.fail(w, r, nil, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	next := r.URL.Query().Get("next")
	if next != "" {
		next = safeNext(next)
	}
	// Signing out clears the cookie, so one still here expired or was ended.
	views.LoginPage(views.LoginForm{Setup: state.Required, SetupCodeNeeded: state.CodeNeeded, SetupCodeSet: state.CodeSet, Next: next,
		SessionEnded: auth.SessionToken(r) != ""}).Render(r.Context(), w)
}

func (s *Server) renderLogin(w http.ResponseWriter, r *http.Request, form views.LoginForm, err error) {
	if s.reply(w, r, nil, err) {
		return
	}
	status := http.StatusBadRequest
	if public, ok := apperr.As(err); ok {
		status = public.Status
		form.Error = public.Message
		retryAfter(w, public)
	} else if err != nil {
		s.fail(w, r, nil, err)
		return
	}
	render(w, r, status, views.LoginPage(form))
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if err := readForm(w, r); err != nil {
		s.renderLogin(w, r, views.LoginForm{}, err)
		return
	}
	username := r.PostFormValue("username")
	form := views.LoginForm{Username: strings.TrimSpace(username), Next: safeNext(r.PostFormValue("next"))}
	principal, err := s.Auth.Login(r.Context(), username, r.PostFormValue("password"), s.client(r))
	var required *auth.CodeRequired
	if errors.As(err, &required) {
		setChallengeCookie(w, r, required.Token)
		if s.reply(w, r, object{"twoFactorRequired": true}, nil) {
			return
		}
		html(w)
		views.LoginPage(views.LoginForm{Code: true, Next: form.Next}).Render(r.Context(), w)
		return
	}
	if err != nil {
		s.renderLogin(w, r, form, err)
		return
	}
	signedIn(w, r, principal, form.Next)
}

// loginCode is the second step of a two-factor sign-in.
func (s *Server) loginCode(w http.ResponseWriter, r *http.Request) {
	form := views.LoginForm{Code: true}
	if err := readForm(w, r); err != nil {
		s.renderLogin(w, r, form, err)
		return
	}
	form.Next = safeNext(r.PostFormValue("next"))
	principal, err := s.Auth.CompleteLogin(r.Context(), auth.ChallengeToken(r), r.PostFormValue("code"), s.client(r))
	if apperr.Is(err, "SIGN_IN_EXPIRED") {
		clearChallengeCookie(w, r)
		form.Code = false
	}
	if err != nil {
		s.renderLogin(w, r, form, err)
		return
	}
	clearChallengeCookie(w, r)
	signedIn(w, r, principal, form.Next)
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	form := views.LoginForm{Setup: true}
	// The form is shown as setup stands after the attempt, so one sent as the
	// time without a code ran out comes back asking for the code.
	render := func(err error) {
		form.SetupCodeNeeded, form.SetupCodeSet = s.Auth.SetupCode()
		s.renderLogin(w, r, form, err)
	}
	if err := readForm(w, r); err != nil {
		render(err)
		return
	}
	form.Username = strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	if password != r.PostFormValue("confirmation") {
		form.ConfirmationError = true
		render(apperr.New("PASSWORD_MISMATCH", 400, "Passwords do not match."))
		return
	}
	principal, err := s.Auth.CompleteSetup(r.Context(), r.PostFormValue("username"), password, r.PostFormValue("bootstrapCode"), s.client(r))
	if err != nil {
		render(err)
		return
	}
	signedIn(w, r, principal, "/")
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, request *Request) {
	// Keep the cookie until the session is gone, so a failed sign-out can be
	// retried from this browser instead of leaving a live session behind.
	if err := s.Auth.Logout(r.Context(), request.Principal.Token, request.Client); errors.Is(err, db.ErrLudockUpdating) {
		s.fail(w, r, request, err)
		return
	} else if err != nil {
		log.Error("Could not end a session")
		s.fail(w, r, request, apperr.New("LOGOUT_FAILED", 503, "Ludock could not end this session. Try signing out again."))
		return
	}
	clearSessionCookie(w, r)
	if s.reply(w, r, nil, nil) {
		return
	}
	w.Header().Set("Clear-Site-Data", `"cache", "cookies", "storage"`)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
