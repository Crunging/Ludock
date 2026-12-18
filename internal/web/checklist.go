package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/authz"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/monitor"
	"github.com/Crunging/Ludock/internal/notify"
	"github.com/Crunging/Ludock/internal/schedtime"
	"github.com/Crunging/Ludock/internal/schedules"
	"github.com/Crunging/Ludock/internal/servers"
	"github.com/Crunging/Ludock/internal/web/views"
)

// The "Finish setting up" list on the server list. Each item is worked out
// from the product's state on every load; only dismissals are stored.

const checklistDismissedSetting = "checklist.dismissed"

var checklistKeys = []string{views.ChecklistAlerts, views.ChecklistBackups, views.ChecklistFolders, views.ChecklistRecovery, views.ChecklistAddress,
	views.ChecklistServers, views.ChecklistTwoFactor}

// checklistState is what decides which items show.
type checklistState struct {
	// AlertsOn: a destination is on and hasn't only failed. Otherwise
	// Unproven is one that is on but has never delivered, and Reason why.
	AlertsOn                       bool
	Unproven                       notify.Destination
	UnprovenReason                 string
	Unbacked, Unrecovered          []string
	Blocked, Suspended             []views.ChecklistServer
	BackupOptions, RecoveryOptions []views.ConfirmOption
	// LocalHost is the loopback or private host players are shown, or "".
	LocalHost string
	// Unmanaged names containers that look like games Ludock doesn't manage.
	Unmanaged []string
	TwoFactor bool
	Dismissed []string
}

// alertsWorking reports whether a destination is on and hasn't only
// failed; if none is, it names one that is on but has never delivered.
func alertsWorking(configurations []notify.Configuration, healths map[notify.Destination]notify.Health) (bool, notify.Destination, string) {
	var unproven notify.Destination
	reason := ""
	for _, c := range configurations {
		if !c.Ready() || !c.Config.Alerts.Includes(notify.ServerProblems|notify.FailedWork) {
			continue
		}
		h := healths[c.Destination]
		if !h.Failed || h.Delivered {
			return true, "", ""
		}
		if unproven == "" {
			unproven, reason = c.Destination, h.Reason
		}
	}
	return false, unproven, reason
}

func checklistItems(state checklistState) []views.ChecklistItem {
	var items []views.ChecklistItem
	add := func(item views.ChecklistItem) {
		if !slices.Contains(state.Dismissed, item.Key) {
			items = append(items, item)
		}
	}
	if !state.AlertsOn {
		add(views.ChecklistItem{Key: views.ChecklistAlerts, Destination: state.Unproven, Reason: state.UnprovenReason})
	}
	if len(state.Unbacked) > 0 || len(state.Suspended) > 0 {
		add(views.ChecklistItem{Key: views.ChecklistBackups, Names: state.Unbacked, Options: state.BackupOptions,
			Blocked: state.Blocked, Suspended: state.Suspended})
	} else if len(state.Blocked) > 0 {
		add(views.ChecklistItem{Key: views.ChecklistFolders, Blocked: state.Blocked})
	}
	if len(state.Unrecovered) > 0 {
		add(views.ChecklistItem{Key: views.ChecklistRecovery, Names: state.Unrecovered, Options: state.RecoveryOptions})
	}
	if state.LocalHost != "" {
		add(views.ChecklistItem{Key: views.ChecklistAddress, Host: state.LocalHost, Loopback: loopbackHost(state.LocalHost)})
	}
	if len(state.Unmanaged) > 0 {
		add(views.ChecklistItem{Key: views.ChecklistServers, Names: state.Unmanaged})
	}
	if !state.TwoFactor {
		add(views.ChecklistItem{Key: views.ChecklistTwoFactor})
	}
	return items
}

func loopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Unmap().IsLoopback()
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// localHost reports a host that only reaches players on the same computer or
// network: a loopback, private, or link-local address, or a name that only
// local networks resolve.
func localHost(host string) bool {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if address, err := netip.ParseAddr(host); err == nil {
		address = address.Unmap()
		return address.IsLoopback() || address.IsPrivate() || address.IsLinkLocalUnicast() || address.IsUnspecified()
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	if !strings.Contains(host, ".") || loopbackHost(host) {
		return true
	}
	for _, suffix := range []string{".local", ".lan", ".home", ".home.arpa", ".internal"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// backupSlots are the nightly backup times, in the order they're used:
// quarter hours from 04:00 to 05:45, then five and ten minutes past those.
// Common daylight-saving changes happen between midnight and 03:00, so
// every slot exists and keeps its spacing on those nights.
var backupSlots = func() []string {
	var slots []string
	for offset := 0; offset < 15; offset += 5 {
		for quarter := range 8 {
			minute := 4*60 + quarter*15 + offset
			slots = append(slots, fmt.Sprintf("%02d:%02d", minute/60, minute%60))
		}
	}
	return slots
}()

func nightlyBackup(at, timezone string) schedules.Input {
	return schedules.Input{Kind: "recurring", Action: "backup", Enabled: true, Time: at, Timezone: timezone,
		Days: []int{0, 1, 2, 3, 4, 5, 6}}
}

// backupTimes gives each server a slot clear of its own schedules first,
// since a clash can skip a run. Different servers can share a backup time.
func backupTimes(taken []schedules.Input, plans [][]schedules.Input, timezone string, now int64) []string {
	matcher := schedules.SameTimes{Now: now}
	busy := func(at string, list []schedules.Input) bool {
		candidate := nightlyBackup(at, timezone)
		return slices.ContainsFunc(list, func(input schedules.Input) bool {
			// A paused backup still needs its slot when it resumes.
			input.Enabled = true
			return matcher.Same(candidate, input)
		})
	}
	uses := make(map[string]int)
	pick := func(other []schedules.Input) string {
		best := ""
		for _, slot := range backupSlots {
			if _, known := uses[slot]; !known {
				uses[slot] = boolInt(busy(slot, taken))
			}
			if (best != "" && uses[slot] >= uses[best]) || busy(slot, other) {
				continue
			}
			best = slot
			if uses[slot] == 0 {
				break
			}
		}
		return best
	}
	times := make([]string, len(plans))
	for i, other := range plans {
		at := pick(other)
		if at == "" {
			at = pick(nil)
		}
		times[i] = at
		uses[at]++
	}
	return times
}

// backsUp reports a recurring schedule that takes a backup.
func backsUp(schedule schedules.Schedule) bool {
	return schedule.Kind == "recurring" && (schedule.Action == "backup" || (schedule.Action == "restart" && schedule.CreateBackup))
}

type checklistTarget struct {
	ID, Name, Time string
	Revision       int64
	// Warn and Wait: a schedule can warn this server's players and wait
	// for them to leave.
	Warn, Wait bool
	// Suspended: its backup schedules are all suspended, so another would
	// only run beside them once they are put right.
	Suspended bool
}

// A replacement can keep a server's name and ID while changing its game or data.
func (t checklistTarget) confirmation() string {
	key := fmt.Sprintf("%s/%d", t.ID, t.Revision)
	if t.Time == "" {
		return key
	}
	return fmt.Sprintf("%s/%s/%t/%t", key, t.Time, t.Warn, t.Wait)
}

func confirmedTargets(targets []checklistTarget, confirmed []string) []checklistTarget {
	targets = slices.DeleteFunc(targets, func(target checklistTarget) bool {
		return target.Suspended || !slices.Contains(confirmed, target.confirmation())
	})
	if len(targets) != len(confirmed) {
		return nil
	}
	return targets
}

// backupTargets assigns times only to servers that need a new schedule.
func (s *Server) backupTargets(ctx context.Context, user *db.SessionUser, all []servers.View, timezone string) ([]checklistTarget, error) {
	if settings, _, err := s.App.Backups.SavedSettings(ctx); err != nil || settings == nil {
		return nil, err
	}
	var targets []checklistTarget
	var taken []schedules.Input
	var plans [][]schedules.Input
	for _, view := range all {
		list, err := s.App.Schedules.List(ctx, user, view.ID)
		if err != nil {
			return nil, err
		}
		var other []schedules.Input
		covered, suspended := false, false
		for _, schedule := range list {
			if backsUp(schedule) {
				taken = append(taken, schedule.Input)
				if schedule.Enabled && schedule.NextRunUnavailableReason != "" {
					suspended = true
				} else {
					covered = true
				}
			} else if schedule.NextRunAt != 0 {
				other = append(other, schedule.Input)
			}
		}
		if !covered && view.BindingStatus == "active" && canBeBackedUp(&view) && view.Can(authz.BackupsCreate) {
			if !suspended {
				plans = append(plans, other)
			}
			targets = append(targets, checklistTarget{ID: view.ID, Revision: view.BindingRevision, Name: view.DisplayName, Warn: canWarn(&view),
				Wait: s.App.Players.Source.Lists(view.Container), Suspended: suspended})
		}
	}
	times := backupTimes(taken, plans, timezone, db.Now())
	for i := range targets {
		if !targets[i].Suspended {
			targets[i].Time, times = times[0], times[1:]
		}
	}
	return targets, nil
}

// recoveryTargets lists the monitored servers, not paused for maintenance,
// whose game can say it is answering and that don't restart automatically yet.
func (s *Server) recoveryTargets(ctx context.Context, all []servers.View) ([]checklistTarget, error) {
	var targets []checklistTarget
	for _, view := range all {
		if view.BindingStatus != "active" || !monitor.RecoveryOffered(view.Container) {
			continue
		}
		availability, err := s.App.Monitor.Get(ctx, view.ID)
		if err != nil {
			return nil, err
		}
		if availability.Policy.Enabled && !availability.Policy.Maintenance && !availability.Policy.Recover {
			targets = append(targets, checklistTarget{ID: view.ID, Revision: view.BindingRevision, Name: view.DisplayName})
		}
	}
	return targets, nil
}

func personalChecklist(userID string) string { return checklistDismissedSetting + "." + userID }

func (s *Server) checklistDismissed(ctx context.Context, userID string) []string {
	var dismissed []string
	if _, err := s.App.DB.Setting(ctx, checklistDismissedSetting, &dismissed); err != nil {
		return nil
	}
	var personal []string
	if _, err := s.App.DB.Setting(ctx, personalChecklist(userID), &personal); err == nil {
		dismissed = append(dismissed, personal...)
	}
	return dismissed
}

// checklistView reads the state behind every item. A check that fails
// leaves its item out rather than showing one that may be wrong.
func (s *Server) checklistView(r *http.Request, request *Request) views.ChecklistView {
	ctx := r.Context()
	user := request.User()
	state := checklistState{TwoFactor: true, Dismissed: s.checklistDismissed(ctx, user.ID)}
	if healths, err := s.App.Notify.Health(ctx); err == nil {
		state.AlertsOn, state.Unproven, state.UnprovenReason = alertsWorking(s.App.Notify.Configurations(ctx), healths)
	} else {
		state.AlertsOn = true
	}
	if all, err := s.App.Servers.List(ctx, user); err == nil {
		timezone := r.PostForm.Get("timezone")
		if timezone == "" {
			timezone = r.Header.Get("X-Ludock-Timezone")
			if isAPI(r) {
				timezone = r.URL.Query().Get("timezone")
			}
		}
		if _, ok := schedtime.Location(timezone); !ok {
			timezone = "UTC"
		}
		if targets, err := s.backupTargets(ctx, user, all, timezone); err == nil {
			for _, target := range targets {
				if target.Suspended {
					state.Suspended = append(state.Suspended, views.ChecklistServer{ID: target.ID, Name: target.Name})
					continue
				}
				state.Unbacked = append(state.Unbacked, target.Name)
				input := schedules.Input{Action: "backup"}
				input.Considerate(target.Warn, target.Wait)
				state.BackupOptions = append(state.BackupOptions, views.ConfirmOption{Name: target.confirmation(), Label: target.Name, Help: target.Time + " · " + views.PlayersPlan(input), Checked: true})
			}
			for _, view := range all {
				if view.BindingStatus == "active" && !canBeBackedUp(&view) && view.Can(authz.BackupsCreate) {
					// The standalone folder reminder only covers fixable folder issues.
					if len(targets) == 0 && (!backupBlocked(&view) || view.AutoRemove) {
						continue
					}
					state.Blocked = append(state.Blocked, views.ChecklistServer{ID: view.ID, Name: view.DisplayName})
				}
			}
		}
		if targets, err := s.recoveryTargets(ctx, all); err == nil {
			for _, target := range targets {
				state.Unrecovered = append(state.Unrecovered, target.Name)
				state.RecoveryOptions = append(state.RecoveryOptions, views.ConfirmOption{Name: target.confirmation(), Label: target.Name, Checked: true})
			}
		}
		// Players see the page's host until an address is saved.
		if host := pageHost(r); localHost(host) && slices.ContainsFunc(all, func(view servers.View) bool {
			return view.Connection != nil && view.Connection.Host == ""
		}) {
			state.LocalHost = host
		}
	}
	if !slices.Contains(state.Dismissed, views.ChecklistServers) {
		if containers, err := s.App.Observer.Unmanaged(ctx); err == nil {
			for _, container := range containers {
				if container.Game != "unknown" && !container.Chosen && !container.ControlsHost {
					state.Unmanaged = append(state.Unmanaged, container.Name)
				}
			}
		}
	}
	if record, err := s.App.DB.FindUserByID(ctx, user.ID); err == nil && record != nil {
		state.TwoFactor = record.TwoFactor
	}
	return views.ChecklistView{Items: checklistItems(state)}
}

func (s *Server) checklistResult(w http.ResponseWriter, r *http.Request, request *Request, v views.ChecklistView) {
	if !isAPI(r) {
		s.renderAdmin(w, r, request, http.StatusOK, views.Checklist(v))
		return
	}
	if err := s.recheckAdmin(r.Context(), request); err != nil {
		s.fail(w, r, request, err)
		return
	}
	if v.Error != "" {
		s.fail(w, r, request, apperr.New("CHECKLIST_CHANGED", 409, strings.TrimSpace(v.Notice+" "+v.Error)))
		return
	}
	s.reply(w, r, checklistReply(v), nil)
}

func (s *Server) checklistFragment(w http.ResponseWriter, r *http.Request, request *Request) {
	v := s.checklistView(r, request)
	v.KeepResult = true
	// Reading Docker takes a moment; the account may have changed meanwhile.
	s.checklistResult(w, r, request, v)
}

// One click backs up each server once, even when clicked twice.
var checklistBackups sync.Mutex

// scheduleNightlyBackups makes an ordinary nightly backup schedule, owned by
// the administrator who clicked, for each server that has none, as
// considerate to players as a new schedule.
func (s *Server) scheduleNightlyBackups(w http.ResponseWriter, r *http.Request, request *Request) {
	ctx := r.Context()
	timezone := strings.TrimSpace(r.PostFormValue("timezone"))
	if _, ok := schedtime.Location(timezone); !ok || timezone == "" {
		s.fail(w, r, request, apperr.New("INVALID_REQUEST", 400, "Unknown time zone"))
		return
	}
	if err := s.recheckAdmin(ctx, request); err != nil {
		s.fail(w, r, request, err)
		return
	}
	checklistBackups.Lock()
	defer checklistBackups.Unlock()
	all, err := s.App.Servers.ListNow(ctx, request.User())
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	targets, err := s.backupTargets(ctx, request.User(), all, timezone)
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	targets = confirmedTargets(targets, r.PostForm["server"])
	if len(targets) == 0 {
		v := s.checklistView(r, request)
		v.Error = "Backup plans changed. No schedules were added. Please review the current suggestions."
		s.checklistResult(w, r, request, v)
		return
	}
	var scheduled []string
	var failure error
	for _, target := range targets {
		input := nightlyBackup(target.Time, timezone)
		input.Considerate(target.Warn, target.Wait)
		// Each schedule's write checks this session and the administrator
		// role again, as either may end while earlier ones are made.
		if _, err := s.App.Schedules.CreateAsAdmin(ctx, request.User(), request.Principal.TokenHash, target.ID, target.Revision, input); err != nil {
			if public, ok := apperr.As(err); !ok || public.Status == http.StatusUnauthorized || public.Status == http.StatusForbidden {
				s.fail(w, r, request, err)
				return
			}
			failure = err
			continue
		}
		scheduled = append(scheduled, target.Name+" at "+target.Time)
	}
	v := s.checklistView(r, request)
	if len(scheduled) > 0 {
		v.Notice = "Nightly backups scheduled: " + strings.Join(scheduled, ", ") + " (" + timezone + ")."
	}
	if failure != nil {
		v.Error = "Some backups couldn’t be scheduled: " + publicMessage(failure)
	}
	s.checklistResult(w, r, request, v)
}

// enableRecovery turns on automatic restart for each server the
// confirmation named that still has it off.
func (s *Server) enableRecovery(w http.ResponseWriter, r *http.Request, request *Request) {
	ctx := r.Context()
	if err := s.recheckAdmin(ctx, request); err != nil {
		s.fail(w, r, request, err)
		return
	}
	all, err := s.App.Servers.ListNow(ctx, request.User())
	var targets []checklistTarget
	if err == nil {
		targets, err = s.recoveryTargets(ctx, all)
	}
	if err != nil {
		s.fail(w, r, request, err)
		return
	}
	targets = confirmedTargets(targets, r.PostForm["server"])
	if len(targets) == 0 {
		v := s.checklistView(r, request)
		v.Error = "The selected servers changed. Please review the current suggestions."
		s.checklistResult(w, r, request, v)
		return
	}
	var enabled, changed []string
	for _, target := range targets {
		if err := s.App.Monitor.SetRecovery(ctx, request.User().ID, request.Principal.TokenHash, target.ID, target.Revision, true); err != nil {
			if apperr.Is(err, "RECOVERY_CHANGED") {
				changed = append(changed, target.Name)
				continue
			}
			s.fail(w, r, request, authz.AdminMutationError(err))
			return
		}
		s.audit(r, request, "server.recovery.enabled", target.ID, nil)
		enabled = append(enabled, target.Name)
	}
	v := s.checklistView(r, request)
	if len(enabled) > 0 {
		v.Notice = "Automatic restart is on for " + views.NameList(enabled) + "."
	}
	if len(changed) > 0 {
		v.Error = "Ludock couldn’t turn on automatic restart for " + views.NameList(changed) + ". Review the current suggestions."
	}
	w.Header().Set("HX-Trigger", "availability-changed")
	s.checklistResult(w, r, request, v)
}

func (s *Server) restoreChecklist(w http.ResponseWriter, r *http.Request, request *Request) {
	userID := request.User().ID
	err := s.App.DB.AdminMutation(r.Context(), userID, request.Principal.TokenHash, db.Now(), func(tx *sql.Tx) error {
		for _, key := range []string{checklistDismissedSetting, personalChecklist(userID)} {
			if err := s.App.DB.SetSetting(r.Context(), tx, key, []string{}); err != nil {
				return err
			}
		}
		return s.App.DB.WriteAudit(r.Context(), tx, db.AuditEntry{UserID: userID, Action: "checklist.restored", TargetType: "settings", IPAddress: request.Client.IP})
	})
	if err != nil {
		s.fail(w, r, request, authz.AdminMutationError(err))
		return
	}
	if s.reply(w, r, nil, nil) {
		return
	}
	s.renderAdmin(w, r, request, http.StatusOK, views.Alert("success", "Setup suggestions restored. Open Servers to see what’s left."))
}

func (s *Server) dismissChecklistItem(w http.ResponseWriter, r *http.Request, request *Request) {
	ctx := r.Context()
	key := r.PathValue("item")
	if !slices.Contains(checklistKeys, key) {
		s.fail(w, r, request, apperr.New("NOT_FOUND", 404, "Not found"))
		return
	}
	setting := checklistDismissedSetting
	if key == views.ChecklistTwoFactor {
		setting = personalChecklist(request.User().ID)
	}
	err := s.App.DB.AdminMutation(ctx, request.User().ID, request.Principal.TokenHash, db.Now(), func(tx *sql.Tx) error {
		var dismissed []string
		value, found, err := db.RawSetting(ctx, tx, setting)
		if err != nil {
			return err
		}
		if found {
			// A damaged value is replaced.
			_ = json.Unmarshal([]byte(value), &dismissed)
		}
		if slices.Contains(dismissed, key) {
			return nil
		}
		dismissed = append(dismissed, key)
		if err := s.App.DB.SetSetting(ctx, tx, setting, dismissed); err != nil {
			return err
		}
		return s.App.DB.WriteAudit(ctx, tx, db.AuditEntry{UserID: request.User().ID, Action: "checklist.dismissed",
			TargetType: "settings", Details: map[string]string{"item": key}, IPAddress: request.Client.IP})
	})
	if err != nil {
		s.fail(w, r, request, authz.AdminMutationError(err))
		return
	}
	v := s.checklistView(r, request)
	s.checklistResult(w, r, request, v)
}
