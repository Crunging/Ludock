package web

import (
	"net/http"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/backups"
	"github.com/Crunging/Ludock/internal/web/views"
)

func backupIssues(issues []backups.Issue) []object {
	rows := make([]object, 0, len(issues))
	for _, i := range issues {
		rows = append(rows, object{"code": i.Code, "message": i.Message})
	}
	return rows
}

func (s *Server) archivesReply(w http.ResponseWriter, r *http.Request, request *Request, b views.BackupsView) {
	if err := s.assertArchives(r, request, b.ServerID); err != nil {
		s.fail(w, r, request, err)
		return
	}
	if b.HistoryError != "" {
		s.fail(w, r, request, apperr.New("HISTORY_UNAVAILABLE", 503, b.HistoryError))
		return
	}
	rows := make([]object, 0, len(b.Backups))
	for _, a := range b.Backups {
		entry := object{"id": a.ID, "createdAt": a.CreatedAt, "size": a.Size, "checksum": a.Checksum, "state": a.State, "game": a.GameType,
			"reason": a.Reason, "keptAt": a.KeptAt, "note": a.Note, "roots": a.Roots, "missing": a.Missing, "folderAway": a.FolderAway,
			"copyState": a.CopyState, "fromCopy": a.FromCopy, "copyAway": a.CopyAway, "copying": a.Copying, "copyError": a.CopyError, "retryAt": a.CopyRetryAt}
		if fit, ok := b.Fits[a.ID]; ok {
			entry["dataMoved"], entry["restoreRefusal"] = fit.Moved, fit.Refusal
		}
		if c := b.Checks[a.ID]; c != nil {
			entry["check"] = operationReply(c, true)
			entry["lastCheck"] = views.BackupCheckLabel(c, a.ID)
		}
		rows = append(rows, entry)
	}
	writeJSON(w, 200, object{"items": rows, "folderIssue": b.FolderIssue, "canRestore": b.CanRestore && b.Ready(), "bindingRevision": b.BindingRevision, "setAside": b.SetAside})
}

func (s *Server) archiveFolderReply(w http.ResponseWriter, r *http.Request, request *Request, b *views.BackupBrowser) {
	if b.Error != "" {
		s.fail(w, r, request, apperr.New("BACKUP_BROWSE_FAILED", 409, b.Error))
		return
	}
	if root := r.URL.Query().Get("root"); root != "" && b.Root.ID != root {
		s.fail(w, r, request, apperr.New("FOLDER_NOT_FOUND", 404, "This backup has no such data folder."))
		return
	}
	rows := make([]object, 0, len(b.Entries))
	for _, e := range b.Entries {
		rows = append(rows, object{"name": e.Name, "type": e.Type, "size": e.Size, "modifiedAt": e.ModifiedAt, "items": e.Items})
	}
	s.adminReply(w, r, request, object{"items": rows, "root": b.Root.ID, "roots": b.Roots, "path": b.Path, "total": b.Total, "canRestore": b.CanRestore,
		"restoreRefusal": b.Fit.Refusal, "dataMoved": b.Fit.Moved, "withoutBackup": b.WithoutBackup, "bindingRevision": b.BindingRevision})
}
