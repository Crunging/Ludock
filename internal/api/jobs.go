package api

import (
	"net/url"
	"strings"

	"github.com/Crunging/Ludock/internal/ops"
)

// A job has one public command, POST route and durable operation kind.
// Both clients use this table to submit work and describe it to the owner.
type JobRoute struct {
	Command string
	Kind    string
	Pattern string
}

var (
	Start       = JobRoute{"servers start", ops.KindStart, "/servers/{id}/start"}
	Stop        = JobRoute{"servers stop", ops.KindStop, "/servers/{id}/stop"}
	Restart     = JobRoute{"servers restart", ops.KindRestart, "/servers/{id}/restart"}
	Update      = JobRoute{"servers update", ops.KindUpdate, "/servers/{id}/updates"}
	Backup      = JobRoute{"backups create", ops.KindBackup, "/servers/{id}/backups"}
	CheckBackup = JobRoute{"backups check", ops.KindBackupCheck, "/servers/{id}/backups/{backup}/check"}
	Restore     = JobRoute{"backups restore", ops.KindRestore, "/servers/{id}/restores"}
	UndoRestore = JobRoute{"backups undo", ops.KindUndoRestore, "/servers/{id}/restores/undo"}
)

func (route JobRoute) Path(id, backup string) string {
	path := strings.Replace(route.Pattern, "{id}", Segment(id), 1)
	return strings.Replace(path, "{backup}", Segment(backup), 1)
}

func Segment(value string) string {
	// A literal dot segment can redirect a malformed request to a parent route.
	if value == "." || value == ".." {
		return strings.Repeat("%2E", len(value))
	}
	return url.PathEscape(value)
}
