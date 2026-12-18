package web

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/monitor"
	"github.com/Crunging/Ludock/internal/players"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/update"
	"github.com/Crunging/Ludock/internal/web/views"
)

func serverReply(row views.ServerRow, admin bool) object {
	v := row.Server
	data := object{"id": v.ID, "name": v.DisplayName, "game": v.GameType, "gameName": v.GameName, "state": v.State, "status": row.Status().Label, "health": v.Health, "stateSince": v.StateSince, "address": row.Address,
		"binding": v.BindingStatus, "bindingRevision": v.BindingRevision, "permissions": v.Permissions, "canWarn": row.Warn, "canBackup": row.CanBackup, "players": playerReading(row.Players)}
	if admin {
		data["customName"], data["savedAddress"], data["sharingPaused"], data["imageUpdate"] = v.CustomName, v.SavedAddress, v.SharingPaused, row.ImageUpdate
	}
	if len(row.CPU) > 0 {
		last := row.CPU[len(row.CPU)-1]
		data["cpuPercent"], data["sampledAt"] = last.CPU, last.At
	}
	if b := v.LatestBackup; row.BackupSummary && b != nil {
		data["latestBackup"] = object{"createdAt": b.CreatedAt, "size": b.Size, "reason": b.Reason}
	}
	if a := v.ActiveOperation; a != nil {
		data["operation"] = object{"id": a.ID, "kind": a.Kind, "status": a.Status, "phase": a.Phase}
	}
	return data
}

func (s *Server) listServers(w http.ResponseWriter, r *http.Request, request *Request) {
	list := s.serverList(r, request, fullList)
	rows := make([]object, 0, len(list.Rows))
	for _, row := range list.Rows {
		rows = append(rows, serverReply(row, list.Admin))
	}
	s.reply(w, r, object{"items": rows, "total": list.Total, "stale": list.DiscoveryUnavailable, "paused": list.Paused, "shareUnavailable": list.ShareUnavailable}, nil)
}

func (s *Server) inspectServer(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	d, err := s.detail(r, request, id, "overview", servers.SnapshotOptions{Fresh: true, Stats: true})
	if err == nil {
		err = s.overview(r, request, d)
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	result := serverReply(d.Row, d.Admin)
	v := d.Row.Server
	result["stale"], result["note"] = d.DiscoveryUnavailable, d.PlayerNote
	if d.Availability != nil && !d.Removed {
		result["monitoring"], result["outageSince"] = d.Availability.Policy, d.Availability.State.Since
		result["automaticRestart"] = object{"supported": monitor.RecoveryOffered(v.Container), "last": d.Recovery.Last, "lastAt": d.Recovery.LastAt, "pending": d.Recovery.Pending}
		result["emptyStopAt"], result["stoppedEmpty"] = d.EmptyStopAt, d.StoppedEmpty
	}
	if v.Connection != nil {
		result["addressSource"] = v.Connection.Source
	}
	if v.Exit != nil {
		result["lastExit"] = object{"code": v.Exit.Code, "outOfMemory": v.Exit.OOMKilled, "startedAt": v.Exit.Started}
	}
	game := d.Row.Game
	states := map[players.Game]string{players.NotChecked: "not_checked", players.Waiting: "waiting", players.Answering: "answering", players.NotAnswering: "not_answering", players.Unknown: "unknown"}
	result["gameAnswer"], result["answeredAt"] = states[game.State], game.AnsweredAt
	disks := make([]object, 0, len(d.Disk.Folders))
	for _, folder := range d.Disk.Folders {
		disk := object{"total": folder.TotalBytes, "used": folder.UsedBytes, "available": folder.AvailableBytes, "measuredAt": folder.MeasuredAt, "unknown": folder.Unknown, "alertSince": folder.AlertSince}
		if d.FolderPaths {
			disk["path"] = folder.Path
		}
		disks = append(disks, disk)
	}
	result["disks"] = disks
	if stats := d.Stats; stats != nil {
		result["resources"] = object{"cpuPercent": stats.CPUPercent, "memoryMB": stats.MemUsageMB, "memoryLimitMB": stats.MemLimitMB, "memoryLimited": stats.MemLimited}
	}
	if d.Admin {
		result["image"], result["detectedName"], result["removed"], result["restoreBlocked"] = v.Image, v.DetectedName, d.Removed, d.UndoBlocked
		ports := []object{}
		for _, port := range views.PublishedPorts(v.Ports) {
			ports = append(ports, object{"public": port.Public, "private": port.Private, "protocol": port.Type})
		}
		result["ports"] = ports
		if v.Image != "" && v.BindingStatus == "active" {
			result["container"] = v.Name
		}
		check := s.App.Checks.Status(r.Context(), id, v.Container.ID)
		result["updateCheck"] = checkReply(check)
		result["imageUpdate"] = !d.DiscoveryUnavailable && check != nil && check.State == update.CheckAvailable && s.App.Checks.Enabled(r.Context())
	}
	if d.FolderPaths {
		folders := make([]object, 0, len(v.FileRoots))
		for _, f := range v.FileRoots {
			folders = append(folders, object{"id": f.ID, "name": f.Name})
		}
		result["folders"] = folders
	}
	if n := d.NextSchedule; n != nil {
		result["nextSchedule"] = object{"id": n.ID, "action": n.Action, "nextRunAt": n.NextRunAt}
	}
	if waiting := d.WaitingSchedule; waiting != nil {
		result["waitingSchedule"] = object{"id": waiting.ID, "action": waiting.Action, "waitingUntil": waiting.WaitingUntil, "canCancel": d.WaitingCancel}
	}
	current, err := s.Auth.Recheck(r.Context(), request.Principal)
	if err == nil {
		_, err = s.App.Authz.Assert(r.Context(), &current.User, id, authz.ServerView)
	}
	if err == nil && d.Admin {
		err = s.recheckAdmin(r.Context(), request)
	}
	s.reply(w, r, result, err)
}

func playerReading(view views.PlayersView) object {
	result := object{"supported": view.Listed, "running": view.Running}
	if read := view.Reading; read != nil {
		result["checkedAt"], result["failed"], result["via"] = read.CheckedAt, read.Failed, read.Via
		if !read.Failed {
			result["online"], result["max"], result["names"] = read.Online, read.Max, read.Names
			if view.Moderation != nil {
				keys := map[string]string{}
				for _, name := range read.Names {
					if players.Actionable(view.Moderation, read, name) {
						keys[name] = players.OnlineKey(read, name)
					}
				}
				result["keys"] = keys
			}
		}
	}
	return result
}

func (s *Server) onlinePlayers(w http.ResponseWriter, r *http.Request, request *Request) {
	id := r.PathValue("id")
	d, err := s.detail(r, request, id, "overview", servers.SnapshotOptions{})
	if err == nil && d.Row.Players.Listed && d.Row.Players.Running {
		s.App.Players.CheckAndWait(r.Context(), id, 15*time.Second)
		current, recheckErr := s.Auth.Recheck(r.Context(), request.Principal)
		if recheckErr != nil {
			s.fail(w, r, request, recheckErr)
			return
		}
		request.Principal = current
		d, err = s.detail(r, request, id, "overview", servers.SnapshotOptions{})
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	writeJSON(w, 200, playerReading(d.Row.Players))
}

func checkReply(c *update.CheckStatus) any {
	if c == nil {
		return nil
	}
	return object{"state": c.State, "checkedAt": c.CheckedAt, "failed": c.Failed, "configProblem": c.ConfigProblem, "triedAt": c.TriedAt}
}

func updateReply(v views.UpdateView) object {
	result := object{"serverId": v.ServerID, "checksEnabled": !v.ChecksOff, "check": checkReply(v.Check)}
	if c := v.Capability; c != nil {
		result["updatesOnStart"] = c.UpdatesOnStart
		if c.Image != "" {
			result["image"], result["available"], result["reason"] = c.Image, c.Available, c.UnavailableReason
			result["canBackup"], result["noData"], result["bindingRevision"] = v.CanBackup, v.NoData, v.BindingRevision
		}
	}
	return result
}

// An unmanaged container has no logical server ID yet. Use a stable choice
// for this exact candidate so a replacement with the same name cannot win.
func candidateID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:16])
}

func unmanagedReply(v views.AddServersView) object {
	rows := make([]object, 0, len(v.Containers))
	for _, c := range v.Containers {
		saved := v.Saved[c.External]
		rows = append(rows, object{"id": candidateID(c.ID), "name": c.Name, "game": c.Game, "fixedGame": c.FixedGame, "state": c.State, "displayName": c.DisplayName, "image": c.Image, "controlsHost": c.ControlsHost, "savedBackups": saved.Backups, "savedSchedules": saved.Schedules, "savedShares": saved.People, "missingName": saved.MissingName})
	}
	return object{"items": rows}
}

func (s *Server) candidate(r *http.Request, request *Request, choice string) (string, error) {
	v, err := s.addServersView(r, request)
	if err != nil {
		return "", err
	}
	if v.Error != "" {
		return "", apperr.New("DISCOVERY_FAILED", 503, v.Error)
	}
	for _, c := range v.Containers {
		if candidateID(c.ID) == choice {
			return c.ID, nil
		}
	}
	return "", apperr.New("CONTAINER_CHANGED", 409, "This container changed. Check the list of available containers again.")
}
