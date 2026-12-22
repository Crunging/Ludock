// Package authz decides what an account may do with a logical server.
// Discovery is not permission: only grants make a server visible to
// non-administrators, within their role's ceiling.
package authz

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Crunging/Ludock/internal/apperr"
	"github.com/Crunging/Ludock/internal/db"
	"github.com/Crunging/Ludock/internal/identity"
	"github.com/Crunging/Ludock/internal/logging"
)

var log = logging.New("authorization")

type Capability string

const (
	ServerView      Capability = "server.view"
	ServerStart     Capability = "server.start"
	ServerStop      Capability = "server.stop"
	ServerRestart   Capability = "server.restart"
	LogsRead        Capability = "logs.read"
	ConsoleExecute  Capability = "console.execute"
	FilesRead       Capability = "files.read"
	FilesWrite      Capability = "files.write"
	BackupsCreate   Capability = "backups.create"
	SchedulesManage Capability = "schedules.manage"
	ServerUpdate    Capability = "server.update"
	ServerRecreate  Capability = "server.recreate"
	BackupsRestore  Capability = "backups.restore"
	BackupsRead     Capability = "backups.read"
	BackupsDelete   Capability = "backups.delete"
	ConsoleShell    Capability = "console.shell"
)

// All lists every capability in display order.
var All = []Capability{ServerView, ServerStart, ServerStop, ServerRestart, LogsRead, ConsoleExecute, FilesRead,
	FilesWrite, BackupsCreate, SchedulesManage, ServerUpdate, ServerRecreate, BackupsRestore, BackupsRead,
	BackupsDelete, ConsoleShell}

// readCapabilities are not audited when denied.
var readCapabilities = []Capability{ServerView, LogsRead, FilesRead}

// memberCapabilities are those a member may be given; the rest are for
// administrators.
var memberCapabilities = []Capability{ServerView, ServerStart, ServerStop, ServerRestart, LogsRead, ConsoleExecute,
	FilesRead, FilesWrite, BackupsCreate, SchedulesManage}

// RoleCeiling lists the capabilities a role may be granted.
func RoleCeiling(role db.Role) []Capability {
	switch role {
	case db.RoleAdmin:
		return slices.Clone(All)
	case db.RoleMember:
		return slices.Clone(memberCapabilities)
	}
	return nil
}

// Level names a member's access to a server. It is derived from the stored
// capabilities, which stay the only record of access.
type Level string

const (
	LevelNone   Level = ""
	LevelSee    Level = "see"
	LevelStart  Level = "start"
	LevelRun    Level = "run"
	LevelFull   Level = "full"
	LevelCustom Level = "custom"
)

// Levels lists the named levels, each including the one before.
var Levels = []Level{LevelSee, LevelStart, LevelRun, LevelFull}

var levelCapabilities = map[Level][]Capability{
	LevelSee:   {ServerView},
	LevelStart: {ServerView, ServerStart},
	LevelRun:   {ServerView, ServerStart, ServerStop, ServerRestart, LogsRead, ConsoleExecute},
	LevelFull:  memberCapabilities,
}

// Capabilities lists what a named level allows; other levels allow nothing.
func (l Level) Capabilities() []Capability { return slices.Clone(levelCapabilities[l]) }

// ShareCapabilities reads a submitted level, or a custom choice of
// capabilities. Seeing the server comes with any of them, and changing files
// with reading them. ok is false for a level the form doesn't offer.
func ShareCapabilities(level Level, custom []string) (capabilities []Capability, ok bool) {
	if level != LevelCustom {
		return level.Capabilities(), slices.Contains(Levels, level)
	}
	selected := map[Capability]bool{}
	for _, value := range custom {
		selected[Capability(value)] = true
	}
	if len(selected) > 0 {
		selected[ServerView] = true
	}
	if selected[FilesWrite] {
		selected[FilesRead] = true
	}
	for _, capability := range All {
		if selected[capability] {
			capabilities = append(capabilities, capability)
		}
	}
	// Anything else is refused when saved.
	for value := range selected {
		if !slices.Contains(capabilities, value) {
			capabilities = append(capabilities, value)
		}
	}
	return capabilities, len(capabilities) > 0
}

// LevelOf names a set of capabilities, or LevelCustom when no level matches.
func LevelOf(capabilities []Capability) Level {
	if !slices.Contains(capabilities, ServerView) {
		return LevelNone
	}
	var sorted []Capability
	for _, capability := range All {
		if slices.Contains(capabilities, capability) {
			sorted = append(sorted, capability)
		}
	}
	for _, level := range Levels {
		if slices.Equal(sorted, levelCapabilities[level]) {
			return level
		}
	}
	return LevelCustom
}

type Grant struct {
	ServerID     string
	Capabilities []Capability
	UpdatedAt    int64
}

type Service struct {
	DB      *db.DB
	Servers *identity.Store
	// Rechecking, when set, runs through tx as AssertIn begins. Tests use it
	// to take access away between a request's first check and its write.
	Rechecking func(tx *sql.Tx)
}

// CurrentActor resolves the current account state for requests, streams,
// jobs, and schedules. A role carried in a queued payload or a stale session
// lookup is never an authorization authority.
func (s *Service) CurrentActor(ctx context.Context, actor *db.SessionUser) (*db.SessionUser, error) {
	if actor == nil {
		return nil, nil
	}
	user, err := s.DB.FindUserByID(ctx, actor.ID)
	if err != nil || user == nil || user.Disabled {
		return nil, err
	}
	return &db.SessionUser{ID: user.ID, Username: user.Username, Role: user.Role}, nil
}

var errNotAdmin = apperr.New("FORBIDDEN", 403, "Only an administrator can do that")

// AdminMutationError turns a db.AdminMutation rejection into a public error.
func AdminMutationError(err error) error {
	switch {
	case errors.Is(err, db.ErrSessionGone):
		return apperr.New("AUTHENTICATION_REQUIRED", 401, "Authentication required")
	case errors.Is(err, db.ErrNotAdmin):
		return errNotAdmin
	}
	return err
}

// AssertAdministrator requires the actor to be an enabled administrator now.
func (s *Service) AssertAdministrator(ctx context.Context, actor *db.SessionUser) (*db.SessionUser, error) {
	current, err := s.CurrentActor(ctx, actor)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Role != db.RoleAdmin {
		return nil, errNotAdmin
	}
	return current, nil
}

// parseCapabilities never turns a corrupt grant into broad or default
// authorization.
func parseCapabilities(value string) []Capability {
	var raw []any
	if json.Unmarshal([]byte(value), &raw) != nil {
		return nil
	}
	var result []Capability
	for _, capability := range All {
		if slices.Contains(raw, any(string(capability))) {
			result = append(result, capability)
		}
	}
	return result
}

func encodeCapabilities(capabilities []Capability) string {
	encoded, _ := json.Marshal(capabilities)
	return string(encoded)
}

func (s *Service) UserGrants(ctx context.Context, userID string) ([]Grant, error) {
	return db.Collect(ctx, s.DB, func(row db.Scanner) (grant Grant, err error) {
		var capabilities string
		err = row.Scan(&grant.ServerID, &capabilities, &grant.UpdatedAt)
		grant.Capabilities = parseCapabilities(capabilities)
		return grant, err
	}, `SELECT server_id, capabilities_json, updated_at FROM server_grants WHERE user_id = ? ORDER BY server_id`, userID)
}

// UserGrant reads one assignment without treating binding availability as
// revocation.
func (s *Service) UserGrant(ctx context.Context, userID, serverID string) (*Grant, error) {
	return userGrant(ctx, s.DB, userID, serverID)
}

func userGrant(ctx context.Context, q db.RowQueryer, userID, serverID string) (*Grant, error) {
	var capabilities string
	grant := Grant{ServerID: serverID}
	err := q.QueryRowContext(ctx, "SELECT capabilities_json, updated_at FROM server_grants WHERE user_id=? AND server_id=?",
		userID, serverID).Scan(&capabilities, &grant.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	grant.Capabilities = parseCapabilities(capabilities)
	return &grant, nil
}

func (s *Service) Effective(ctx context.Context, actor *db.SessionUser, serverID string) ([]Capability, error) {
	capabilities, _, err := s.Access(ctx, actor, serverID)
	return capabilities, err
}

var accessQuery = `SELECT u.role, u.disabled, g.capabilities_json, ` + identity.ServerColumns("s") +
	` FROM logical_servers s LEFT JOIN users u ON u.id = ?
    LEFT JOIN server_grants g ON g.user_id = u.id AND g.server_id = s.id`

// Access returns the actor's current capabilities on a server and the
// server they apply to, read together in one query. The server is nil when
// it does not exist.
func (s *Service) Access(ctx context.Context, actor *db.SessionUser, serverID string) ([]Capability, *identity.Server, error) {
	if actor == nil {
		return nil, nil, nil
	}
	return access(s.DB.QueryRowContext(ctx, accessQuery+" WHERE s.id = ?", actor.ID, serverID), actor.ID)
}

func access(row interface{ Scan(...any) error }, actorID string) ([]Capability, *identity.Server, error) {
	var role, grant sql.NullString
	var disabled sql.NullInt64
	server, err := identity.ScanServer(row, &role, &disabled, &grant)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !role.Valid || disabled.Int64 != 0 {
		return nil, server, nil
	}
	user := &db.SessionUser{ID: actorID, Role: db.Role(role.String)}
	var assigned []Capability
	if grant.Valid {
		assigned = parseCapabilities(grant.String)
	}
	return roleCapabilities(user, server, assigned), server, nil
}

// EffectiveAll is Effective for many servers, reading the account and its
// grants once. It returns the current account, or nil once it is gone.
func (s *Service) EffectiveAll(ctx context.Context, actor *db.SessionUser, servers []identity.Server) (*db.SessionUser, map[string][]Capability, error) {
	user, err := s.CurrentActor(ctx, actor)
	if err != nil || user == nil {
		return nil, nil, err
	}
	assigned := map[string][]Capability{}
	if user.Role != db.RoleAdmin {
		rows, err := s.DB.QueryContext(ctx, "SELECT server_id, capabilities_json FROM server_grants WHERE user_id = ?", user.ID)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var serverID, raw string
			if err := rows.Scan(&serverID, &raw); err != nil {
				return nil, nil, err
			}
			assigned[serverID] = parseCapabilities(raw)
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	result := make(map[string][]Capability, len(servers))
	for index := range servers {
		result[servers[index].ID] = roleCapabilities(user, &servers[index], assigned[servers[index].ID])
	}
	return user, result, nil
}

// roleCapabilities applies the account's role to its grant on a server.
// Administrators keep full use of a server whose sharing is paused.
func roleCapabilities(user *db.SessionUser, server *identity.Server, assigned []Capability) []Capability {
	if user.Role == db.RoleAdmin {
		// Without a container, administrators keep the server's status,
		// history, and backup archives. None of these reads Docker or mutates it.
		if server.Status == identity.StatusActive {
			return slices.Clone(All)
		}
		return []Capability{ServerView, BackupsRead, BackupsDelete}
	}
	if server.Status != identity.StatusActive || server.SharingPaused || !slices.Contains(assigned, ServerView) {
		return nil
	}
	var result []Capability
	for _, capability := range RoleCeiling(user.Role) {
		if !slices.Contains(assigned, capability) {
			continue
		}
		if capability == FilesWrite && !slices.Contains(assigned, FilesRead) {
			continue
		}
		result = append(result, capability)
	}
	return result
}

func (s *Service) Has(ctx context.Context, actor *db.SessionUser, serverID string, capability Capability) (bool, error) {
	capabilities, err := s.Effective(ctx, actor, serverID)
	return slices.Contains(capabilities, capability), err
}

// VisibleIDsIn checks visibility in the snapshot used to read history.
// Fleet lists omit removed servers. A specific server keeps its history.
func VisibleIDsIn(ctx context.Context, tx *sql.Tx, actor *db.SessionUser, serverID string) ([]string, error) {
	if actor == nil {
		return nil, nil
	}
	query := accessQuery
	args := []any{actor.ID}
	if serverID == "" {
		query += " WHERE NOT (" + identity.RemovedServer + ")"
	} else {
		query += " WHERE s.id = ?"
		args = append(args, serverID)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var visible []string
	for rows.Next() {
		held, server, err := access(rows, actor.ID)
		if err != nil {
			return nil, err
		}
		if slices.Contains(held, ServerView) {
			visible = append(visible, server.ID)
		}
	}
	return visible, rows.Err()
}

// ErrServerNotFound covers a nonexistent server, a suspended identity, and
// an unassigned server alike, without disclosing another user's resources.
var ErrServerNotFound = apperr.New("SERVER_NOT_FOUND", 404, "Server not found")

var errInsufficient = apperr.New("FORBIDDEN", 403, "You can’t do that on this server")

// ErrAccessEnded tells a member a server was shared with them and no longer
// is, which tells them nothing they didn't know.
var ErrAccessEnded = apperr.New("ACCESS_ENDED", 403, "Your access to this server ended. Ask an administrator if you still need it.")

// PausedMessage is what members are told about a server shared with them
// while a change to it waits for an administrator, in its schedules' words.
func PausedMessage(name string) string {
	return name + " is paused until an administrator confirms a change to it"
}

// InactiveShares names only servers waiting for confirmation. Other
// unavailable shares change the empty list without identifying a server.
func (s *Service) InactiveShares(ctx context.Context, actor *db.SessionUser) (paused []identity.Server, unavailable bool, err error) {
	user, err := s.CurrentActor(ctx, actor)
	if err != nil || user == nil || user.Role == db.RoleAdmin {
		return nil, false, err
	}
	// The pause outlasts the container being gone for a while, such as
	// between a compose down and up.
	rows, err := s.DB.QueryContext(ctx, `SELECT g.capabilities_json, `+identity.ServerColumns("s")+` FROM server_grants g
    JOIN logical_servers s ON s.id = g.server_id WHERE g.user_id = ? AND (s.sharing_paused = 1 OR s.status <> 'active')
      AND NOT (`+identity.RemovedServer+`)
    ORDER BY s.panel_name, s.id`, user.ID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		server, err := identity.ScanServer(rows, &raw)
		if err != nil {
			return nil, false, err
		}
		unpaused := *server
		unpaused.Status, unpaused.SharingPaused = identity.StatusActive, false
		if !slices.Contains(roleCapabilities(user, &unpaused, parseCapabilities(raw)), ServerView) {
			continue
		}
		if server.SharingPaused {
			paused = append(paused, *server)
		} else {
			unavailable = true
		}
	}
	return paused, unavailable, rows.Err()
}

// unseen is why a server is hidden from a member: paused for them, their
// access ended, or, for anyone who never had it, not found.
func (s *Service) unseen(ctx context.Context, actor *db.SessionUser, server *identity.Server) error {
	if server == nil {
		return ErrServerNotFound
	}
	user, err := s.CurrentActor(ctx, actor)
	if err != nil {
		return err
	}
	if user == nil || user.Role == db.RoleAdmin {
		return ErrServerNotFound
	}
	paused, _, err := s.InactiveShares(ctx, user)
	if err != nil {
		return err
	}
	if index := slices.IndexFunc(paused, func(item identity.Server) bool { return item.ID == server.ID }); index >= 0 {
		return apperr.New("SERVER_PAUSED", 409, PausedMessage(paused[index].DisplayName))
	}
	// Someone it is still shared with, such as one whose server is missing
	// in Docker, keeps seeing what everyone sees.
	grant, err := s.UserGrant(ctx, user.ID, server.ID)
	if err != nil {
		return err
	}
	if grant != nil && slices.Contains(grant.Capabilities, ServerView) {
		return ErrServerNotFound
	}
	// Sharing is audited with the capabilities given or removed, so one that
	// included seeing the server proves they had it.
	var shared bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_log WHERE target_type = 'server' AND target_id = ?
    AND action = 'server.sharing.updated' AND json_valid(details_json) AND details_json->>'userId' = ?
    AND (EXISTS(SELECT 1 FROM json_each(details_json, '$.capabilities') WHERE value = ?3)
      OR EXISTS(SELECT 1 FROM json_each(details_json, '$.removed') WHERE value = ?3)))`, server.ID, user.ID, string(ServerView)).Scan(&shared); err != nil {
		return err
	}
	if shared {
		return ErrAccessEnded
	}
	return ErrServerNotFound
}

// Hidden reports a refusal that hides a server from the account: not found,
// paused for them, or their access ended.
func Hidden(err error) bool {
	return apperr.Is(err, "SERVER_NOT_FOUND") || apperr.Is(err, "SERVER_PAUSED") || apperr.Is(err, "ACCESS_ENDED")
}

// Assert requires a capability and returns the server.
func (s *Service) Assert(ctx context.Context, actor *db.SessionUser, serverID string, capability Capability) (*identity.Server, error) {
	capabilities, server, err := s.Access(ctx, actor, serverID)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(capabilities, ServerView) {
		s.auditDenial(ctx, actor, serverID, capability)
		return nil, s.unseen(ctx, actor, server)
	}
	if !slices.Contains(capabilities, capability) {
		s.auditDenial(ctx, actor, serverID, capability)
		return nil, errInsufficient
	}
	return server, nil
}

// AssertIn is Assert for a write, through its tx: the request's session is
// still the actor's and valid, and the account holds every capability on the
// server now. Refusals are not audited, since they roll back with tx.
func (s *Service) AssertIn(ctx context.Context, tx *sql.Tx, actorID, tokenHash, serverID string, capabilities ...Capability) error {
	if s.Rechecking != nil {
		s.Rechecking(tx)
	}
	if err := db.AssertSession(ctx, tx, actorID, tokenHash, db.Now()); err != nil {
		return AdminMutationError(err)
	}
	return assertAccountIn(ctx, tx, actorID, serverID, capabilities)
}

// AssertAccountIn is AssertIn for queued work, which runs on its account's
// authority rather than a session's.
func (s *Service) AssertAccountIn(ctx context.Context, tx *sql.Tx, actorID, serverID string, capabilities ...Capability) error {
	if s.Rechecking != nil {
		s.Rechecking(tx)
	}
	return assertAccountIn(ctx, tx, actorID, serverID, capabilities)
}

func assertAccountIn(ctx context.Context, tx *sql.Tx, actorID, serverID string, capabilities []Capability) error {
	held, _, err := access(tx.QueryRowContext(ctx, accessQuery+" WHERE s.id = ?", actorID, serverID), actorID)
	if err != nil {
		return err
	}
	if !slices.Contains(held, ServerView) {
		return ErrServerNotFound
	}
	for _, capability := range capabilities {
		if !slices.Contains(held, capability) {
			return errInsufficient
		}
	}
	return nil
}

func (s *Service) auditDenial(ctx context.Context, actor *db.SessionUser, serverID string, capability Capability) {
	if slices.Contains(readCapabilities, capability) {
		return
	}
	// An ID that is no server's, such as a forged route's, isn't stored.
	if !identity.ValidID(serverID) {
		serverID = ""
	}
	entry := db.AuditEntry{Action: "authorization.denied", TargetType: "server", TargetID: serverID,
		Details: map[string]string{"capability": string(capability)}}
	if current, _ := s.CurrentActor(ctx, actor); current != nil {
		entry.UserID = current.ID
	}
	if err := s.DB.WriteAudit(ctx, nil, entry); err != nil {
		log.Error("Could not write an audit entry", logging.F("action", entry.Action))
	}
}

func invalidGrant(message string) error { return apperr.New("INVALID_GRANT", 400, message) }

// validCapabilities checks capabilities for a member, in display order.
func validCapabilities(input []Capability) ([]Capability, error) {
	for _, capability := range input {
		if !slices.Contains(memberCapabilities, capability) {
			return nil, invalidGrant("Only administrators can do that")
		}
	}
	var capabilities []Capability
	for _, capability := range All {
		if slices.Contains(input, capability) {
			capabilities = append(capabilities, capability)
		}
	}
	if len(capabilities) > 0 && !slices.Contains(capabilities, ServerView) {
		return nil, invalidGrant("Every kind of access includes seeing the server")
	}
	if slices.Contains(capabilities, FilesWrite) && !slices.Contains(capabilities, FilesRead) {
		return nil, invalidGrant("Changing files also needs reading them")
	}
	return capabilities, nil
}

// Share is one member's access to a server.
type Share struct {
	UserID, Username string
	Disabled         bool
	Capabilities     []Capability
	Level            Level
}

// Sharing lists the members a server is shared with, by name.
func (s *Service) Sharing(ctx context.Context, serverID string) ([]Share, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT u.id, u.username, u.disabled, g.capabilities_json FROM server_grants g
    JOIN users u ON u.id = g.user_id WHERE g.server_id = ? AND u.role = ? ORDER BY u.username`, serverID, string(db.RoleMember))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var shares []Share
	for rows.Next() {
		var share Share
		var capabilities string
		if err := rows.Scan(&share.UserID, &share.Username, &share.Disabled, &capabilities); err != nil {
			return nil, err
		}
		share.Capabilities = parseCapabilities(capabilities)
		share.Level = LevelOf(share.Capabilities)
		if share.Level != LevelNone {
			shares = append(shares, share)
		}
	}
	return shares, rows.Err()
}

// Share sets a member's access to a server; no capabilities removes it. The
// actor's session and administrator role are rechecked inside the
// transaction.
func (s *Service) Share(ctx context.Context, actor *db.SessionUser, tokenHash, userID, serverID string, capabilities []Capability) error {
	return s.ShareFrom(ctx, actor, tokenHash, userID, serverID, nil, nil, capabilities)
}

// ShareFrom checks the binding and access shown when the form opened.
// An empty slice expects no access. An explicit removal skips both checks.
func (s *Service) ShareFrom(ctx context.Context, actor *db.SessionUser, tokenHash, userID, serverID string, revision *int64, previous, capabilities []Capability) error {
	administrator, err := s.AssertAdministrator(ctx, actor)
	if err != nil {
		return err
	}
	err = s.DB.AdminMutation(ctx, administrator.ID, tokenHash, db.Now(), func(tx *sql.Tx) error {
		if previous != nil {
			grant, err := userGrant(ctx, tx, userID, serverID)
			if err != nil {
				return err
			}
			var current []Capability
			if grant != nil {
				current = grant.Capabilities
			}
			if !slices.Equal(current, previous) {
				return apperr.New("SHARING_CHANGED", 409, "This person’s access changed. Review the current list before saving again.")
			}
		}
		return s.ShareIn(ctx, tx, administrator.ID, userID, serverID, revision, capabilities)
	})
	if err != nil {
		return AdminMutationError(err)
	}
	s.DB.PruneAuditIfNeeded(ctx)
	return nil
}

// ShareIn is Share inside a db.AdminMutation, such as one creating the member.
func (s *Service) ShareIn(ctx context.Context, tx *sql.Tx, adminID, userID, serverID string, revision *int64, input []Capability) error {
	capabilities, err := validCapabilities(input)
	if err != nil {
		return err
	}
	var role string
	err = tx.QueryRowContext(ctx, "SELECT role FROM users WHERE id = ?", userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return apperr.New("USER_NOT_FOUND", 404, "User not found")
	}
	if err != nil {
		return err
	}
	if db.Role(role) != db.RoleMember {
		return invalidGrant("Administrators can already use every server")
	}
	var current int64
	err = tx.QueryRowContext(ctx, "SELECT binding_revision FROM logical_servers WHERE id = ? AND NOT ("+identity.RemovedServer+")",
		serverID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrServerNotFound
	}
	if err != nil {
		return err
	}
	// A replacement before the first grant has no sharing to pause.
	if revision != nil && current != *revision {
		return apperr.New("SHARING_CHANGED", 409, "The server changed in Docker. Review it before sharing again.")
	}
	details := map[string]any{"userId": userID, "capabilities": capabilities}
	if len(capabilities) == 0 {
		// The removal records what was removed, which outlasts the grant's
		// own entry in the audit log and says their access ended.
		var removed string
		err = tx.QueryRowContext(ctx, "DELETE FROM server_grants WHERE user_id = ? AND server_id = ? RETURNING capabilities_json", userID, serverID).Scan(&removed)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		} else if err == nil {
			details["removed"] = parseCapabilities(removed)
		}
		details["capabilities"] = []Capability{}
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO server_grants (user_id, server_id, capabilities_json, updated_at)
      VALUES (?, ?, ?, ?) ON CONFLICT (user_id, server_id) DO UPDATE SET capabilities_json = excluded.capabilities_json,
      updated_at = excluded.updated_at`, userID, serverID, encodeCapabilities(capabilities), db.Now())
	}
	if err != nil {
		return err
	}
	return s.DB.WriteAudit(ctx, tx, db.AuditEntry{UserID: adminID, Action: "server.sharing.updated", TargetType: "server",
		TargetID: serverID, Details: details})
}
