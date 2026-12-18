package web

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strconv"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/auth"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/web/views"
)

// sharingView reads who a server is shared with, for administrators.
func (s *Server) sharingView(r *http.Request, request *Request, serverID string) (views.SharingView, error) {
	// Discovery can replace the binding we need to look up.
	current, discoveryErr := s.App.Servers.Refresh(r.Context())
	server, err := s.App.Authz.Assert(r.Context(), request.User(), serverID, authz.ServerView)
	if err != nil {
		return views.SharingView{}, err
	}
	v := views.SharingView{ServerID: server.ID, ServerName: server.DisplayName,
		BindingStatus: server.Status, BindingRevision: server.BindingRevision, SharingPaused: server.SharingPaused}
	container, found := current[server.ContainerID]
	v.ControlsHost = container.ControlsHost
	v.HostAccessUnknown = discoveryErr != nil || !found
	if v.Shares, err = s.App.Authz.Sharing(r.Context(), server.ID); err != nil {
		return v, err
	}
	users, err := s.App.DB.ListUsers(r.Context())
	if err != nil {
		return v, err
	}
	for _, user := range users {
		shared := slices.ContainsFunc(v.Shares, func(share authz.Share) bool { return share.UserID == user.ID })
		if user.Role == db.RoleMember && !user.Disabled && !shared {
			v.People = append(v.People, user)
		}
	}
	return v, nil
}

// sharingResult re-renders the Sharing tab with the outcome of a change.
// Errors keep the share form's choices.
func (s *Server) sharingResult(w http.ResponseWriter, r *http.Request, request *Request, err error, change func(*views.SharingView)) {
	// An account that is no longer an administrator is shown no list.
	if s.adminRefused(w, r, request, err) {
		return
	}
	if isAPI(r) {
		if err != nil {
			s.fail(w, r, request, err)
			return
		}
		var view views.SharingView
		change(&view)
		s.adminReply(w, r, request, accessResult(view.Notice, view.Link))
		return
	}
	v, viewErr := s.sharingView(r, request, r.PathValue("id"))
	if viewErr != nil {
		s.fail(w, r, request, viewErr)
		return
	}
	if err != nil {
		v.Error = publicMessage(err)
	}
	if change != nil {
		change(&v)
	}
	// Building the list waits on Docker; a refused change shows it only to
	// an administrator still.
	s.renderResult(w, r, request, err, views.SharingContent(v))
}

var (
	errNoLevel  = apperr.New("INVALID_GRANT", 400, "Choose what they can do")
	errOldShare = apperr.New("SHARING_CHANGED", 400, "This form is out of date. Review the current list before saving again.")
)

// shareServer shares a server with a member, or with someone new: their
// account, invite link, and access are made together.
func (s *Server) shareServer(w http.ResponseWriter, r *http.Request, request *Request) {
	serverID, person, username := r.PathValue("id"), r.PostFormValue("person"), r.PostFormValue("username")
	level := authz.Level(r.PostFormValue("level"))
	notice, link, err := s.share(r, request, serverID, person, username, level)
	s.sharingResult(w, r, request, err, func(v *views.SharingView) {
		if apperr.Is(err, "SHARING_CHANGED") {
			return
		}
		if err != nil {
			v.DraftPerson, v.DraftName, v.DraftLevel = person, username, level
			v.DraftCustom, _ = authz.ShareCapabilities(authz.LevelCustom, r.PostForm["capability"])
			return
		}
		v.Notice, v.Link = notice, link
	})
}

func (s *Server) share(r *http.Request, request *Request, serverID, person, username string, level authz.Level) (string, *views.LinkResult, error) {
	capabilities, ok := authz.ShareCapabilities(level, r.PostForm["capability"])
	if !ok {
		return "", nil, errNoLevel
	}
	revision, err := strconv.ParseInt(r.PostFormValue("bindingRevision"), 10, 64)
	if err != nil {
		return "", nil, errOldShare
	}
	// Discovery applies binding changes, such as paused sharing, first.
	if _, err := s.App.Servers.RefreshNow(r.Context()); err != nil {
		return "", nil, err
	}
	if person != "new" {
		if err := s.App.Authz.ShareFrom(r.Context(), request.User(), request.Principal.TokenHash, person, serverID, &revision, []authz.Capability{}, capabilities); err != nil {
			return "", nil, err
		}
		go s.App.Events.SharingChanged(context.Background(), person, serverID)
		return "Shared with " + s.username(r, person, "them") + ".", nil, nil
	}
	if _, ok := auth.RequestOrigin(r); !ok {
		return "", nil, errNoOrigin
	}
	user, link, err := s.App.Auth.InviteUser(r.Context(), request.Principal, username, db.RoleMember, request.Client,
		func(tx *sql.Tx, id string) error {
			return s.App.Authz.ShareIn(r.Context(), tx, request.User().ID, id, serverID, &revision, capabilities)
		})
	if err != nil {
		return "", nil, err
	}
	return "Shared with " + user.Username + ". Send them this link to choose a password and sign in.", linkView(r, user.Username, link), nil
}

// username is the account's name, or fallback when it can't be read.
func (s *Server) username(r *http.Request, id, fallback string) string {
	if user, _ := s.App.DB.FindUserByID(r.Context(), id); user != nil {
		return user.Username
	}
	return fallback
}

// changeShare changes or ends a member's access to a server.
func (s *Server) changeShare(w http.ResponseWriter, r *http.Request, request *Request) {
	serverID, userID := r.PathValue("id"), r.PathValue("user")
	level := authz.Level(r.PostFormValue("level"))
	capabilities, ok := authz.ShareCapabilities(level, r.PostForm["capability"])
	revision, err := strconv.ParseInt(r.PostFormValue("bindingRevision"), 10, 64)
	if level == "none" {
		// Revoking a saved grant must still work while Docker is offline.
		err = s.App.Authz.Share(r.Context(), request.User(), request.Principal.TokenHash, userID, serverID, nil)
	} else if !ok {
		err = errNoLevel
	} else if err != nil || len(r.PostForm["previous"]) == 0 {
		err = errOldShare
	} else if _, err = s.App.Servers.RefreshNow(r.Context()); err == nil {
		var previous []authz.Capability
		for _, value := range r.PostForm["previous"] {
			previous = append(previous, authz.Capability(value))
		}
		err = s.App.Authz.ShareFrom(r.Context(), request.User(), request.Principal.TokenHash, userID, serverID, &revision, previous, capabilities)
	}
	if err == nil {
		go s.App.Events.SharingChanged(context.Background(), userID, serverID)
	}
	name := s.username(r, userID, "them")
	s.sharingResult(w, r, request, err, func(v *views.SharingView) {
		switch {
		case err != nil:
		case level == "none":
			v.Notice = "Stopped sharing with " + name + "."
		default:
			v.Notice = "Changed " + name + "’s access to “" + views.LevelName(authz.LevelOf(capabilities)) + "”."
		}
	})
}
