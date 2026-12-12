package web

import (
	"context"

	"github.com/Crunging/Ludock/internal/backups"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/ops"
	"github.com/Crunging/Ludock/internal/web/views"
)

func (s *Server) backupCoverage(ctx context.Context, user *db.SessionUser, latest map[string]backups.ArchiveStatus) views.BackupCoverage {
	all, err := s.App.Servers.List(ctx, user)
	offline := err != nil
	if offline {
		all, err = s.App.Servers.ListSaved(ctx, user)
	}
	if err != nil || latest == nil {
		return views.BackupCoverage{Unavailable: true}
	}
	ids := make(map[string]string, len(latest))
	for id, archive := range latest {
		ids[id] = archive.ID
	}
	checks, err := s.App.Runner.LatestBackupChecks(ctx, ids)
	if err != nil {
		log.Warn("Could not read backup check results")
	}
	coverage := views.BackupCoverage{SchedulesUnknown: offline}
	var blocked map[string]bool
	if !offline {
		blocked = s.undoBlockedAmong(ctx, all)
	}
	for _, server := range all {
		row := views.BackupCoverageRow{ID: server.ID, Name: server.DisplayName, Archive: latest[server.ID]}
		row.Check = checks[row.Archive.ID]
		if row.Check != nil && row.Check.Status == ops.Failed {
			coverage.Failed++
		}
		if row.Archive.CreatedAt != 0 && !row.Archive.Missing && !row.Archive.Unchecked {
			coverage.Found++
		}
		if last, err := s.App.Runner.LastOutcome(ctx, server.ID, ops.KindBackup); err != nil {
			row.Attempt = "Couldn’t check last attempt"
		} else if last != nil && last.Status != ops.Succeeded {
			row.Attempt = "Last attempt " + last.Status
		}
		switch {
		case offline:
			row.Blocked = "Can’t check server"
		case server.BindingStatus != "active":
			row.Blocked = "Server unavailable"
		case server.BackupProblem == backups.ErrNoRoots:
			row.Blocked = "No data folders"
		case !canBeBackedUp(&server) || blocked[server.ID]:
			row.Blocked = "Can’t back up"
		default:
			list, err := s.App.Schedules.List(ctx, user, server.ID)
			if err != nil {
				coverage.SchedulesUnknown = true
				row.Plan = "Couldn’t check schedules"
				break
			}
			for _, item := range list {
				if !backsUp(item) {
					continue
				}
				switch {
				case !item.Enabled:
					if row.Plan == "" {
						row.Plan = "Paused"
					}
				case item.NextRunUnavailableReason != "":
					row.Plan = "Suspended"
				case item.WaitingUntil != 0:
					row.Waiting = true
				case item.NextRunAt > 0 && (row.Next == 0 || item.NextRunAt < row.Next):
					row.Next = item.NextRunAt
				}
			}
			if row.Next != 0 || row.Waiting {
				coverage.Scheduled++
			}
		}
		coverage.Rows = append(coverage.Rows, row)
	}
	return coverage
}
