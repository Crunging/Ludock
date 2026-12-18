package web

import (
	"net/http"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/schedules"
	"github.com/Crunging/Ludock/internal/web/views"
)

func usersReply(v views.UsersView) object {
	rows := make([]object, 0, len(v.Users))
	for _, u := range v.Users {
		row := object{"id": u.ID, "username": u.Username, "role": u.Role, "disabled": u.Disabled, "twoFactor": u.TwoFactor, "passwordSet": u.PasswordSet,
			"createdAt": u.CreatedAt, "current": u.ID == v.CurrentID, "schedules": v.Schedules[u.ID]}
		if u.Link != nil {
			row["linkPurpose"], row["linkExpiresAt"] = u.Link.Purpose, u.Link.ExpiresAt
		}
		grants := make([]object, 0, len(v.Reach[u.ID]))
		for _, grant := range v.Reach[u.ID] {
			grants = append(grants, object{"id": grant.Server.ID, "name": grant.Server.DisplayName, "level": grant.Level})
		}
		row["servers"] = grants
		rows = append(rows, row)
	}
	return object{"items": rows}
}

// Only the command issuing an invite or reset may return the link.
func accessResult(message string, link *views.LinkResult) object {
	result := object{"message": message}
	if link != nil {
		result["link"], result["username"], result["expiresAt"], result["purpose"] = link.URL, link.Username, link.ExpiresAt, link.Purpose
		result["localOnly"] = link.ThisComputer
	}
	return result
}

func (s *Server) listSharing(w http.ResponseWriter, r *http.Request, request *Request) {
	v, err := s.sharingView(r, request, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	shares := make([]object, 0, len(v.Shares))
	people := make([]object, 0, len(v.People))
	for _, share := range v.Shares {
		shares = append(shares, object{"id": share.UserID, "username": share.Username, "level": share.Level, "disabled": share.Disabled, "capabilities": share.Capabilities})
	}
	for _, user := range v.People {
		people = append(people, object{"id": user.ID, "username": user.Username})
	}
	s.adminReply(w, r, request, object{"items": shares, "available": people, "bindingRevision": v.BindingRevision, "paused": v.SharingPaused, "controlsHost": v.ControlsHost, "hostAccessUnknown": v.HostAccessUnknown, "permissions": authz.RoleCeiling(db.RoleMember)})
}

func scheduleReply(item *schedules.Schedule) object {
	return object{"id": item.ID, "serverId": item.ServerID, "revision": item.Revision, "owner": item.OwnerName, "input": item.Input, "action": item.Action, "enabled": item.Enabled,
		"lastResult": item.LastResult, "lastRunAt": item.LastRunAt, "nextRunAt": item.NextRunAt, "unavailable": item.NextRunUnavailableReason,
		"waitingUntil": item.WaitingUntil, "slot": item.LastSlot, "completedAt": item.CompletedAt, "commandHidden": item.CommandHidden}
}

func (s *Server) schedulesReply(w http.ResponseWriter, r *http.Request, request *Request, v views.SchedulesView) {
	if v.Error != "" {
		s.fail(w, r, request, apperr.New("SCHEDULES_UNAVAILABLE", 409, v.Error))
		return
	}
	rows := make([]object, 0, len(v.Schedules))
	for i := range v.Schedules {
		item := &v.Schedules[i]
		row := scheduleReply(item)
		row["editable"], row["canResume"], row["canCancelWait"] = v.Editable(*item), v.CanResume[item.ID], v.CanCancelWait[item.ID]
		row["sameTime"] = v.SameTime[item.ID]
		if op := item.LastOperation; op != nil {
			row["lastOperation"] = operationReply(op, v.Admin)
			if v.ShowReplies {
				row["reply"] = op.Result.Reply
			}
		}
		rows = append(rows, row)
	}
	writeJSON(w, 200, object{"items": rows, "blocked": v.Blocked, "actions": v.Form.Actions, "canAnnounce": v.Form.CanAnnounce, "canWait": v.Form.CanWait})
}
