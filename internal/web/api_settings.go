package web

import (
	"net/http"
	"strings"

	"github.com/Crunging/Ludock/internal/backups"
	"github.com/Crunging/Ludock/internal/games"
	"github.com/Crunging/Ludock/internal/notify"
	"github.com/Crunging/Ludock/internal/selfupdate"
	"github.com/Crunging/Ludock/internal/update"
	"github.com/Crunging/Ludock/internal/web/views"
)

func (s *Server) supportedGames(w http.ResponseWriter, r *http.Request, request *Request) {
	rows := make([]object, 0, len(games.Integrations))
	for _, game := range games.Integrations {
		f := game.Features()
		rows = append(rows, object{"id": game.GameType, "name": game.Name, "images": game.Repositories,
			"console": f.Console, "consolePort": f.ConsolePort, "serverInput": f.ServerInput, "announcePort": f.AnnouncePort,
			"statusCheck": f.StatusCheck, "statusPort": f.StatusPort, "imageHealthCheck": f.ImageHealthCheck,
			"players": f.Players, "moderation": f.Moderation, "warnings": f.Warnings, "updatesOnStart": f.RestartUpdates})
	}
	s.adminReply(w, r, request, object{"items": rows})
}

func settingsReply(v views.SettingsView) object {
	b, a := v.Backups, v.Advanced
	destinations := make([]object, 0, len(v.Notifications))
	for _, d := range v.Notifications {
		destinations = append(destinations, notificationReply(d))
	}
	return object{
		"host": v.Connection.Host, "imageChecks": v.ImageUpdates.Enabled, "dismissed": v.Dismissed,
		"backups": object{"configured": b.Configured, "roots": b.Roots, "destination": b.Destination, "copyTo": b.CopyTo, "maxGiB": b.MaxGiB, "reserveGiB": b.ReserveGiB, "problem": b.Error},
		"uploads": object{"limit": a.Upload.Limit, "fixed": a.Upload.Fixed},
		"logging": object{"verbose": a.Logging.Verbose, "until": a.Logging.Until, "level": a.Logging.Level, "fixed": a.Logging.Fixed},
		"proxies": object{"trusted": a.Proxies.Trusted, "forwarded": a.Proxies.Forwarded, "fixed": a.Proxies.Fixed},
		"update":  selfReply(v.Ludock, v.Offer), "notifications": destinations,
	}
}

func selfReply(check *update.CheckStatus, offer selfupdate.Offer) object {
	out := object{"check": checkReply(check), "available": offer.Available, "updating": offer.Updating, "reason": offer.Reason,
		"pinned": offer.Pinned, "noCommands": offer.NoCommands, "copyLeft": offer.CopyLeft}
	if last := offer.Last; last != nil {
		out["last"] = object{"id": last.ID, "state": last.State, "from": last.From, "to": last.To, "startedAt": last.StartedAt, "finishedAt": last.FinishedAt, "reason": last.Reason}
	}
	if f := offer.Failed; f != nil {
		out["failed"] = object{"id": f.ID, "reason": f.Reason}
	}
	return out
}

func notificationReply(d views.NotificationDestinationView) object {
	c, h := d.Config, d.Health
	alerts := []string{}
	for _, a := range notify.AlertTypes {
		if c.Alerts.Includes(a) {
			alerts = append(alerts, a.Name())
		}
	}
	row := object{"destination": d.Destination, "label": d.Destination.Label(), "configured": d.Configured, "enabled": d.Enabled, "stored": d.Stored,
		"alerts": alerts, "saved": d.Saved, "failing": h.Failing, "lastTried": h.LastTried, "reason": h.Reason, "delivered": h.Delivered}
	switch d.Destination {
	case notify.Ntfy, notify.Gotify:
		row["url"] = c.URL
	case notify.Telegram:
		row["chatId"] = c.ChatID
	case notify.Email:
		row["host"], row["port"], row["security"] = c.Host, c.Port, c.Security
		row["username"], row["sender"], row["recipients"] = c.Username, c.From, c.To
	}
	return row
}

func deliveryReply(d *notify.Delivery) object {
	if d == nil {
		return nil
	}
	return object{"id": d.ID, "destination": d.Destination, "kind": d.Kind, "alert": d.Alert.Name(), "message": d.Message,
		"state": d.State, "attempts": d.Attempts, "createdAt": d.CreatedAt, "lastAttemptAt": d.LastAttemptAt,
		"deliveredAt": d.DeliveredAt, "nextAttemptAt": d.NextAttemptAt, "lastFailure": d.LastFailure, "paused": d.Paused, "retryable": d.Retryable}
}

func storageReply(b backups.StorageStatus, c views.BackupCoverage) object {
	rows := make([]object, 0, len(c.Rows))
	for _, row := range c.Rows {
		a := row.Archive
		r := object{"id": row.ID, "name": row.Name, "backupId": a.ID, "createdAt": a.CreatedAt, "missing": a.Missing, "unchecked": a.Unchecked, "fromCopy": a.FromCopy,
			"plan": row.Plan, "next": row.Next, "blocked": row.Blocked, "attempt": row.Attempt, "waiting": row.Waiting}
		if row.Check != nil {
			r["check"] = operationReply(row.Check, true)
		}
		rows = append(rows, r)
	}
	removed := make([]object, 0, len(b.Removed))
	for _, row := range b.Removed {
		removed = append(removed, object{"id": row.ID, "name": row.Name, "backups": row.Backups})
	}
	d := b.Data
	return object{"configured": b.Configured, "destination": b.Destination, "archiveBytes": b.ArchiveBytes, "keptBytes": b.KeptBytes, "unlisted": b.Unlisted,
		"maxBytes": b.MaxBytes, "reserveBytes": b.ReserveBytes, "availableBytes": b.AvailableBytes, "issues": backupIssues(b.Issues),
		"copyTo": b.CopyTo, "copyFound": b.CopyFound, "copyAvailableBytes": b.CopyAvailableBytes, "copyIssue": b.CopyIssue,
		"data":     object{"savedAt": d.SavedAt, "copiedAt": d.CopiedAt, "needsCopy": d.NeedsCopy, "problem": d.Problem, "retryAt": d.RetryAt},
		"coverage": object{"items": rows, "found": c.Found, "scheduled": c.Scheduled, "failed": c.Failed, "unavailable": c.Unavailable, "schedulesUnknown": c.SchedulesUnknown}, "removed": removed}
}

func checklistReply(view views.ChecklistView) object {
	servers := func(list []views.ChecklistServer) []object {
		rows := make([]object, 0, len(list))
		for _, server := range list {
			rows = append(rows, object{"id": server.ID, "name": server.Name})
		}
		return rows
	}
	rows := make([]object, 0, len(view.Items))
	for _, v := range view.Items {
		options := make([]object, 0, len(v.Options))
		for _, o := range v.Options {
			id, _, _ := strings.Cut(o.Name, "/")
			options = append(options, object{"id": id, "name": o.Label, "confirmation": o.Name, "plan": o.Help})
		}
		rows = append(rows, object{"key": v.Key, "title": views.ChecklistTitle(v.Key), "names": v.Names, "options": options, "blocked": servers(v.Blocked), "suspended": servers(v.Suspended),
			"host": v.Host, "loopback": v.Loopback, "destination": v.Destination, "reason": v.Reason})
	}
	return object{"items": rows, "notice": view.Notice}
}

func attentionReply(v views.AttentionView) object {
	rows := make([]object, 0, len(v.Items))
	for _, item := range v.Items {
		row := object{"id": item.ID, "kind": item.Kind, "serverId": item.ServerID, "server": item.ServerName, "reason": item.Reason,
			"state": item.State, "binding": item.BindingStatus, "since": item.Since, "outageStartedAt": item.OutageStartedAt, "canStart": item.CanStart,
			"path": item.Path, "percent": item.Percent, "scheduleId": item.ScheduleID, "action": item.Action, "operationId": item.OperationID,
			"operationKind": item.OperationKind, "status": item.Status, "startedAt": item.StartedAt, "updatedAt": item.UpdatedAt,
			"forceStopped": item.ForceStopped, "recovery": item.Recovery, "undoBlocked": item.UndoBlocked, "undone": item.Undone,
			"destination": item.Destination, "version": item.Version}
		if offer := v.TakeOvers[item.ServerID]; offer != nil {
			targets := []object{}
			if t := offer.Likely; t != nil {
				targets = append(targets, object{"id": t.ID, "name": t.Name, "likely": true})
			}
			for _, t := range offer.Others {
				targets = append(targets, object{"id": t.ID, "name": t.Name})
			}
			row["replacements"] = targets
		}
		rows = append(rows, row)
	}
	return object{"items": rows, "dockerProblem": v.DockerProblem, "stale": v.DiscoveryUnavailable}
}
