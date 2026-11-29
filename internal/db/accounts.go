package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/Crunging/Ludock/internal/apperr"
)

type Role string

const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

func ValidRole(value string) bool {
	switch Role(value) {
	case RoleAdmin, RoleMember:
		return true
	}
	return false
}

// User is an account without its password verifier.
type User struct {
	ID        string
	Username  string
	Role      Role
	Disabled  bool
	CreatedAt int64
	TwoFactor bool
	// PasswordSet is false for an invited account that hasn't chosen one.
	PasswordSet bool
	// Link is the account's working invite or reset link, if any.
	Link *AccountLink
}

// UserRecord includes the password verifier.
type UserRecord struct {
	User
	PasswordHash string
}

// SessionUser is the authenticated principal of a request.
type SessionUser struct {
	ID       string
	Username string
	Role     Role
}

// Session is one sign-in listed on the account page.
type Session struct {
	ID         string
	CreatedAt  int64
	ExpiresAt  int64
	LastSeenAt int64
	IPAddress  string
	UserAgent  string
	Current    bool
}

type LoginThrottle struct {
	Failures     int
	BlockedUntil int64
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (d *DB) CountUsers(ctx context.Context) (int, error) {
	var count int
	err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&count)
	return count, err
}

func (d *DB) CreateUser(ctx context.Context, user UserRecord) error {
	_, err := d.ExecContext(ctx, `INSERT INTO users
    (id, username, password_hash, role, disabled, created_at, updated_at)
    VALUES (?, ?, ?, ?, ?, ?, ?)`,
		user.ID, user.Username, user.PasswordHash, string(user.Role), boolInt(user.Disabled), user.CreatedAt, user.CreatedAt)
	return err
}

func findUser(ctx context.Context, q Queryer, column, value string) (*UserRecord, error) {
	var user UserRecord
	var disabled int
	var role string
	err := q.QueryRowContext(ctx, `SELECT id, username, password_hash, role, disabled, created_at, totp_secret IS NOT NULL
    FROM users WHERE `+column+` = ?`, value).Scan(&user.ID, &user.Username, &user.PasswordHash, &role, &disabled, &user.CreatedAt,
		&user.TwoFactor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	user.Role, user.Disabled, user.PasswordSet = Role(role), disabled == 1, user.PasswordHash != ""
	return &user, nil
}

// FindUserByUsername looks up an account case-insensitively.
func (d *DB) FindUserByUsername(ctx context.Context, username string) (*UserRecord, error) {
	return findUser(ctx, d, "username", username)
}

func (d *DB) FindUserByID(ctx context.Context, id string) (*UserRecord, error) {
	return findUser(ctx, d, "id", id)
}

// FindUserIn is FindUserByID through tx.
func FindUserIn(ctx context.Context, tx *sql.Tx, id string) (*UserRecord, error) {
	return findUser(ctx, tx, "id", id)
}

// ListUsers lists accounts by username.
func (d *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := d.QueryContext(ctx, `SELECT users.id, users.username, users.role, users.disabled, users.created_at,
    users.totp_secret IS NOT NULL, users.password_hash != '', links.purpose, links.expires_at
    FROM users LEFT JOIN account_links AS links ON links.user_id = users.id AND links.expires_at > ?
      AND links.password_hash = users.password_hash AND users.disabled = 0
    ORDER BY users.username COLLATE NOCASE`, Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		var user User
		var role string
		var disabled int
		var purpose sql.NullString
		var expiresAt sql.NullInt64
		if err := rows.Scan(&user.ID, &user.Username, &role, &disabled, &user.CreatedAt, &user.TwoFactor, &user.PasswordSet,
			&purpose, &expiresAt); err != nil {
			return nil, err
		}
		user.Role, user.Disabled = Role(role), disabled == 1
		if purpose.Valid {
			user.Link = &AccountLink{Purpose: LinkPurpose(purpose.String), ExpiresAt: expiresAt.Int64}
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// CountEnabledAdmins counts administrators who can sign in.
func (d *DB) CountEnabledAdmins(ctx context.Context) (int, error) {
	var count int
	err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0").Scan(&count)
	return count, err
}

// UpdateUserPassword replaces a password, turns off two-factor sign-in,
// and revokes every session.
func (d *DB) UpdateUserPassword(ctx context.Context, id, passwordHash string, audit AuditEntry) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		if err := RefuseWhileUpdating(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?",
			passwordHash, Now(), id); err != nil {
			return err
		}
		if _, err := ClearTwoFactor(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id); err != nil {
			return err
		}
		return d.WriteAudit(ctx, tx, audit)
	})
}

// UpgradeUserPasswordHash replaces a verifier with stronger parameters
// without signing the account out.
func (d *DB) UpgradeUserPasswordHash(ctx context.Context, id, passwordHash string) error {
	_, err := d.ExecContext(ctx, "UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?", passwordHash, Now(), id)
	return err
}

type SessionInput struct {
	SessionID string
	TokenHash string
	UserID    string
	CreatedAt int64
	ExpiresAt int64
	IPAddress string
	UserAgent string
	// PasswordHash, when set, is the hash the password was verified against.
	// The session is created only while the account still has it and is
	// enabled, in the same statement, so a concurrent reset or disable wins.
	PasswordHash string
	// PasswordOnly also requires that the account has no two-factor sign-in,
	// so enrollment racing a password sign-in wins.
	PasswordOnly bool
	// Audit, when set, commits with the session.
	Audit *AuditEntry
}

// ErrAccountChanged means the account's password or access changed after
// its password was verified.
var ErrAccountChanged = errors.New("account changed during sign-in")

// CreateSession stores a session and drops expired ones.
func (d *DB) CreateSession(ctx context.Context, input SessionInput) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", input.CreatedAt); err != nil {
			return err
		}
		return d.insertSession(ctx, tx, input)
	})
}

func (d *DB) insertSession(ctx context.Context, tx *sql.Tx, input SessionInput) error {
	values := []any{input.TokenHash, input.SessionID, input.UserID, input.CreatedAt, input.ExpiresAt, input.CreatedAt,
		nullable(input.IPAddress), nullable(input.UserAgent)}
	insert := `INSERT INTO sessions
      (token_hash, session_id, user_id, created_at, expires_at, last_seen_at, ip_address, user_agent)
      VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	if input.PasswordHash != "" {
		insert = `INSERT INTO sessions
      (token_hash, session_id, user_id, created_at, expires_at, last_seen_at, ip_address, user_agent)
      SELECT ?, ?, ?, ?, ?, ?, ?, ? FROM users WHERE id = ? AND password_hash = ? AND disabled = 0`
		if input.PasswordOnly {
			insert += " AND totp_secret IS NULL"
		}
		values = append(values, input.UserID, input.PasswordHash)
	}
	result, err := tx.ExecContext(ctx, insert, values...)
	if err != nil {
		return err
	}
	if created, err := result.RowsAffected(); err != nil || created != 1 {
		if err == nil {
			err = ErrAccountChanged
		}
		return err
	}
	if input.Audit != nil {
		return d.WriteAudit(ctx, tx, *input.Audit)
	}
	return nil
}

// ListUserSessions lists unexpired sessions, newest activity first.
func (d *DB) ListUserSessions(ctx context.Context, userID, currentTokenHash string) ([]Session, error) {
	rows, err := d.QueryContext(ctx, `SELECT session_id, token_hash, created_at, expires_at, last_seen_at,
    ip_address, user_agent FROM sessions WHERE user_id = ? AND expires_at > ? ORDER BY last_seen_at DESC`, userID, Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []Session
	for rows.Next() {
		var session Session
		var tokenHash string
		var ip, agent sql.NullString
		if err := rows.Scan(&session.ID, &tokenHash, &session.CreatedAt, &session.ExpiresAt, &session.LastSeenAt, &ip, &agent); err != nil {
			return nil, err
		}
		if session.ID == "" {
			continue
		}
		session.IPAddress, session.UserAgent = ip.String, agent.String
		session.Current = tokenHash == currentTokenHash
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

// DeleteUserSessionByID revokes one of the account's sessions and writes
// audit in the same transaction, while the requesting session tokenHash is
// still valid. Nothing is written when no session matched.
func (d *DB) DeleteUserSessionByID(ctx context.Context, userID, tokenHash, sessionID string, now func() int64, audit AuditEntry) (bool, error) {
	var removed bool
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		if err := AssertSession(ctx, tx, userID, tokenHash, now()); err != nil {
			return err
		}
		if err := RefuseWhileUpdating(ctx, tx); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND session_id = ?", userID, sessionID)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return err
		}
		removed = true
		return d.WriteAudit(ctx, tx, audit)
	})
	return removed && err == nil, err
}

const lastSeenWriteInterval = 60_000

// FindSessionUser resolves a session token hash to its current account.
// Expired sessions and disabled accounts are removed and rejected.
func (d *DB) FindSessionUser(ctx context.Context, tokenHash string, now int64) (*SessionUser, error) {
	var user SessionUser
	var role string
	var disabled int
	var expiresAt, lastSeenAt int64
	err := d.QueryRowContext(ctx, `SELECT users.id, users.username, users.role, users.disabled,
    sessions.expires_at, sessions.last_seen_at
    FROM sessions JOIN users ON users.id = sessions.user_id WHERE sessions.token_hash = ?`, tokenHash).
		Scan(&user.ID, &user.Username, &role, &disabled, &expiresAt, &lastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if disabled == 1 || expiresAt <= now {
		return nil, d.DeleteSession(ctx, tokenHash)
	}
	// Every authenticated request lands here, so avoid a write per request. The
	// value only drives the session list and coarse activity display.
	if now-lastSeenAt >= lastSeenWriteInterval {
		if _, err := d.ExecContext(ctx, "UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?", now, tokenHash); err != nil {
			return nil, err
		}
	}
	user.Role = Role(role)
	return &user, nil
}

// Logout removes one session and writes its audit entry in one transaction.
func (d *DB) Logout(ctx context.Context, tokenHash string, audit AuditEntry) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		if err := RefuseWhileUpdating(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash); err != nil {
			return err
		}
		return d.WriteAudit(ctx, tx, audit)
	})
}

func (d *DB) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}

// Throttle state is read and written inside one transaction so concurrent
// failures cannot lose counts.
func getThrottle(ctx context.Context, tx *sql.Tx, key string, now, windowMs int64) (LoginThrottle, int64, bool, error) {
	var failures int
	var started, blocked int64
	err := tx.QueryRowContext(ctx, `SELECT failures, window_started_at, blocked_until
    FROM login_attempts WHERE attempt_key = ?`, key).Scan(&failures, &started, &blocked)
	if errors.Is(err, sql.ErrNoRows) {
		return LoginThrottle{}, 0, false, nil
	}
	if err != nil {
		return LoginThrottle{}, 0, false, err
	}
	if blocked <= now && now-started >= windowMs {
		_, err := tx.ExecContext(ctx, "DELETE FROM login_attempts WHERE attempt_key = ?", key)
		return LoginThrottle{}, 0, false, err
	}
	return LoginThrottle{Failures: failures, BlockedUntil: blocked}, started, true, nil
}

// GetLoginThrottle returns the active failure count and block for a key. It
// reads without the write lock and deletes an expired row only if it is still
// expired.
func (d *DB) GetLoginThrottle(ctx context.Context, key string, now, windowMs int64) (LoginThrottle, error) {
	var failures int
	var started, blocked int64
	err := d.QueryRowContext(ctx, `SELECT failures, window_started_at, blocked_until
    FROM login_attempts WHERE attempt_key = ?`, key).Scan(&failures, &started, &blocked)
	if errors.Is(err, sql.ErrNoRows) {
		return LoginThrottle{}, nil
	}
	if err != nil {
		return LoginThrottle{}, err
	}
	if blocked <= now && now-started >= windowMs {
		_, err := d.ExecContext(ctx, "DELETE FROM login_attempts WHERE attempt_key = ? AND blocked_until <= ? AND ? - window_started_at >= ?",
			key, now, now, windowMs)
		return LoginThrottle{}, err
	}
	return LoginThrottle{Failures: failures, BlockedUntil: blocked}, nil
}

const loginPruneInterval = 200

var (
	pruneMu            sync.Mutex
	failuresSincePrune int
)

// RecordLoginFailure counts a failure and blocks the key for blockMs once it
// reaches maxFailures. blockMs <= 0 means windowMs.
func (d *DB) RecordLoginFailure(ctx context.Context, key string, now, windowMs int64, maxFailures int, blockMs int64) (LoginThrottle, error) {
	if blockMs <= 0 {
		blockMs = windowMs
	}
	var result LoginThrottle
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		current, started, found, err := getThrottle(ctx, tx, key, now, windowMs)
		if err != nil {
			return err
		}
		failures := current.Failures + 1
		blocked := current.BlockedUntil
		if failures >= maxFailures {
			blocked = now + blockMs
		}
		if !found {
			started = now
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO login_attempts
      (attempt_key, failures, window_started_at, blocked_until, updated_at)
      VALUES (?, ?, ?, ?, ?)
      ON CONFLICT(attempt_key) DO UPDATE SET
        failures = excluded.failures, blocked_until = excluded.blocked_until, updated_at = excluded.updated_at`,
			key, failures, started, blocked, now)
		result = LoginThrottle{Failures: failures, BlockedUntil: blocked}
		return err
	})
	if err != nil {
		return result, err
	}
	pruneMu.Lock()
	failuresSincePrune++
	prune := failuresSincePrune >= loginPruneInterval
	if prune {
		failuresSincePrune = 0
	}
	pruneMu.Unlock()
	if prune {
		err = d.PruneLoginAttempts(ctx, now, windowMs)
	}
	return result, err
}

func (d *DB) ClearLoginThrottle(ctx context.Context, key string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM login_attempts WHERE attempt_key = ?", key)
	return err
}

// PruneLoginAttempts drops rows that no longer block and whose window has long
// since closed. Every distinct source IP creates a row, so a distributed
// attack would otherwise leave them behind indefinitely.
func (d *DB) PruneLoginAttempts(ctx context.Context, now, windowMs int64) error {
	_, err := d.ExecContext(ctx, "DELETE FROM login_attempts WHERE blocked_until <= ? AND updated_at < ?", now, now-windowMs)
	return err
}

type AuditEntry struct {
	UserID     string
	Action     string
	TargetType string
	TargetID   string
	// Details is encoded as JSON; nil stores NULL.
	Details   any
	IPAddress string
}

const auditPruneInterval = 500

var (
	auditMu               sync.Mutex
	auditWritesSincePrune int
)

// auditMaxRows is the rolling window of audit entries kept.
const auditMaxRows = 100_000

// WriteAudit records an audit entry. Failed logins are audited for
// unauthenticated callers, so the log keeps a rolling window. Pass a
// transaction to make the entry part of the owning mutation.
func (d *DB) WriteAudit(ctx context.Context, q Execer, entry AuditEntry) error {
	_, err := d.writeAudit(ctx, q, entry)
	return err
}

// WriteAuditStart records work before it runs. FinishAudit later turns the
// entry into the work's outcome, so Activity lists each piece of work once.
func (d *DB) WriteAuditStart(ctx context.Context, entry AuditEntry) (int64, error) {
	return d.writeAudit(ctx, nil, entry)
}

// FinishAudit sets a started entry's action to the work's outcome, keeping
// when it started. An entry already pruned is written again.
func (d *DB) FinishAudit(ctx context.Context, id int64, entry AuditEntry) error {
	result, err := d.ExecContext(ctx, "UPDATE audit_log SET action=? WHERE id=?", entry.Action, id)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 1 {
		return err
	}
	return d.WriteAudit(ctx, nil, entry)
}

// AuditOperationID is the operation an audit entry belongs to, as SQL over
// audit_log's columns under qualifier ("" or an alias with its dot). SQLite
// uses audit_log_operation_history_idx only for exactly this expression.
func AuditOperationID(qualifier string) string {
	column := qualifier + "details_json"
	return "CASE WHEN json_valid(" + column + ") THEN CASE WHEN json_type(" + column + ", '$.operationId') = 'text' THEN json_extract(" +
		column + ", '$.operationId') END END"
}

// The index is named because the planner otherwise prefers the server's
// history index and reads every entry of that server.
var finishOperationAuditSQL = `UPDATE audit_log INDEXED BY audit_log_operation_history_idx SET action=?, details_json=?
    WHERE ` + AuditOperationID("") + ` = ? AND action=? AND target_type='server' AND target_id=?`

// FinishOperationAudit turns an operation's queued entry into its outcome
// inside the transaction that records the outcome.
func (d *DB) FinishOperationAudit(ctx context.Context, q Execer, operationID, queued string, entry AuditEntry) error {
	details, err := json.Marshal(entry.Details)
	if err != nil {
		return err
	}
	result, err := q.ExecContext(ctx, finishOperationAuditSQL, entry.Action, string(details), operationID, queued, entry.TargetID)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed > 0 {
		return err
	}
	return d.WriteAudit(ctx, q, entry)
}

func (d *DB) writeAudit(ctx context.Context, q Execer, entry AuditEntry) (int64, error) {
	if q == nil {
		q = d.DB
	}
	var details any
	if entry.Details != nil {
		encoded, err := json.Marshal(entry.Details)
		if err != nil {
			return 0, err
		}
		details = string(encoded)
	}
	userID := entry.UserID
	result, err := q.ExecContext(ctx, `INSERT INTO audit_log
    (user_id, action, target_type, target_id, details_json, ip_address, created_at)
    VALUES (?, ?, ?, ?, ?, ?, ?)`,
		nullable(userID), entry.Action, nullable(entry.TargetType), nullable(entry.TargetID), details,
		nullable(entry.IPAddress), Now())
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	auditMu.Lock()
	auditWritesSincePrune++
	auditMu.Unlock()
	if _, ok := q.(*sql.DB); ok {
		return id, d.PruneAuditIfNeeded(ctx)
	}
	return id, nil
}

// PruneAuditIfNeeded flushes deferred maintenance after the owning mutation
// has committed.
func (d *DB) PruneAuditIfNeeded(ctx context.Context) error {
	auditMu.Lock()
	due := auditWritesSincePrune >= auditPruneInterval
	if due {
		auditWritesSincePrune = 0
	}
	auditMu.Unlock()
	if !due {
		return nil
	}
	if err := d.PruneAudit(ctx); err != nil {
		return err
	}
	return d.PruneOperations(ctx)
}

// PruneAudit keeps the newest auditMaxRows entries.
func (d *DB) PruneAudit(ctx context.Context) error {
	_, err := d.ExecContext(ctx, "DELETE FROM audit_log WHERE id <= (SELECT MAX(id) FROM audit_log) - ?", auditMaxRows)
	return err
}

// RowQueryer, Queryer, and Execer are a transaction or the pool.
type RowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type Queryer interface {
	RowQueryer
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// One scans a row's only column.
func One[T any](row Scanner) (T, error) {
	var value T
	err := row.Scan(&value)
	return value, err
}

// Scanner is a row or rows.
type Scanner = interface{ Scan(...any) error }

// Collect scans every row query returns. The rows are closed when it
// returns, so the caller may query again through q.
func Collect[T any](ctx context.Context, q Queryer, scan func(Scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []T
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// Setting reads a JSON setting into target. It reports false when unset.
func (d *DB) Setting(ctx context.Context, key string, target any) (bool, error) {
	return ReadSetting(ctx, d, key, target)
}

// ReadSetting reads a JSON setting through q into target. It reports false
// when unset.
func ReadSetting(ctx context.Context, q RowQueryer, key string, target any) (bool, error) {
	value, found, err := RawSetting(ctx, q, key)
	if err != nil || !found {
		return false, err
	}
	return true, json.Unmarshal([]byte(value), target)
}

// RawSetting reads a setting's JSON through q. It reports false when unset.
func RawSetting(ctx context.Context, q RowQueryer, key string) (string, bool, error) {
	var value string
	err := q.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key=?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// PrefixedSetting is a setting's key without the prefix it was listed by, and
// its JSON.
type PrefixedSetting struct{ Key, Value string }

// SettingsWithPrefix lists the settings whose keys start with prefix, a
// nonempty ASCII string, in key order.
func (d *DB) SettingsWithPrefix(ctx context.Context, prefix string) ([]PrefixedSetting, error) {
	// Every key with the prefix sorts below the prefix with its last byte
	// incremented, so the range uses the key index.
	last := len(prefix) - 1
	end := prefix[:last] + string([]byte{prefix[last] + 1})
	rows, err := d.QueryContext(ctx, "SELECT key, value_json FROM settings WHERE key >= ? AND key < ? ORDER BY key", prefix, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var settings []PrefixedSetting
	for rows.Next() {
		var setting PrefixedSetting
		if err := rows.Scan(&setting.Key, &setting.Value); err != nil {
			return nil, err
		}
		setting.Key = strings.TrimPrefix(setting.Key, prefix)
		settings = append(settings, setting)
	}
	return settings, rows.Err()
}

func (d *DB) SetSetting(ctx context.Context, q Execer, key string, value any) error {
	if q == nil {
		q = d.DB
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO settings(key,value_json) VALUES(?,?)
    ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, key, string(encoded))
	return err
}

func (d *DB) DeleteSetting(ctx context.Context, key string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM settings WHERE key=?", key)
	return err
}

var (
	ErrSetupComplete   = errors.New("an account already exists")
	ErrSessionGone     = errors.New("session revoked")
	ErrPasswordChanged = errors.New("password changed")
	ErrLastAdmin       = errors.New("at least one active admin is required")
	ErrUserNotFound    = errors.New("user not found")
)

// CreateFirstUser inserts the initial administrator only while no account
// exists, so concurrent setup requests create at most one. authorize runs in
// the same transaction, so setup is decided as the account is created.
func (d *DB) CreateFirstUser(ctx context.Context, user UserRecord, audit AuditEntry, session SessionInput, authorize func() error) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return ErrSetupComplete
		}
		if err := authorize(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO users
      (id, username, password_hash, role, disabled, created_at, updated_at) VALUES (?, ?, ?, ?, 0, ?, ?)`,
			user.ID, user.Username, user.PasswordHash, string(user.Role), user.CreatedAt, user.CreatedAt); err != nil {
			return err
		}
		if err := d.WriteAudit(ctx, tx, audit); err != nil {
			return err
		}
		// The first session commits with the account, so a failed setup can
		// be retried instead of reporting setup complete with no way in.
		return d.insertSession(ctx, tx, session)
	})
}

// UpgradePasswordHashIfUnchanged swaps in a stronger verifier unless the
// password was changed meanwhile.
func (d *DB) UpgradePasswordHashIfUnchanged(ctx context.Context, id, oldHash, newHash string) error {
	_, err := d.ExecContext(ctx, `UPDATE users SET password_hash = ?, updated_at = ?
    WHERE id = ? AND password_hash = ? AND disabled = 0`, newHash, Now(), id, oldHash)
	return err
}

// AssertSession confirms through tx that tokenHash is still one of userID's
// unexpired sessions on an enabled account, or returns ErrSessionGone.
func AssertSession(ctx context.Context, tx *sql.Tx, userID, tokenHash string, now int64) error {
	valid, err := sessionValid(ctx, tx, userID, tokenHash, now)
	if err == nil && !valid {
		err = ErrSessionGone
	}
	return err
}

func sessionValid(ctx context.Context, tx *sql.Tx, userID, tokenHash string, now int64) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions JOIN users ON users.id = sessions.user_id
    WHERE sessions.token_hash = ? AND users.id = ? AND users.disabled = 0 AND sessions.expires_at > ?`,
		tokenHash, userID, now).Scan(&count)
	return count == 1, err
}

// ChangePassword replaces the password only while the requesting session is
// still valid and the verifier is the one that was checked. Every session is
// revoked, the replacement session is created, and the throttleKey failure
// counter is cleared in the same transaction.
func (d *DB) ChangePassword(ctx context.Context, userID, tokenHash, oldHash, newHash, throttleKey string, session SessionInput, audit AuditEntry) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		valid, err := sessionValid(ctx, tx, userID, tokenHash, session.CreatedAt)
		if err != nil {
			return err
		}
		if !valid {
			return ErrSessionGone
		}
		if err := RefuseWhileUpdating(ctx, tx); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ? AND password_hash = ?",
			newHash, Now(), userID, oldHash)
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return ErrPasswordChanged
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sessions
      (token_hash, session_id, user_id, created_at, expires_at, last_seen_at, ip_address, user_agent)
      VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			session.TokenHash, session.SessionID, userID, session.CreatedAt, session.ExpiresAt, session.CreatedAt,
			nullable(session.IPAddress), nullable(session.UserAgent)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM login_attempts WHERE attempt_key = ?", throttleKey); err != nil {
			return err
		}
		return d.WriteAudit(ctx, tx, audit)
	})
}

// AdminMutation runs fn in a transaction after confirming that the
// requesting session still belongs to an enabled administrator, and that
// Ludock isn't updating itself.
func (d *DB) AdminMutation(ctx context.Context, adminID, tokenHash string, now int64, fn func(tx *sql.Tx) error) error {
	return d.adminMutation(ctx, adminID, tokenHash, now, true, fn)
}

// SelfUpdateMutation is AdminMutation for Ludock's update itself, which goes
// on while it refuses every other.
func (d *DB) SelfUpdateMutation(ctx context.Context, adminID, tokenHash string, now int64, fn func(tx *sql.Tx) error) error {
	return d.adminMutation(ctx, adminID, tokenHash, now, false, fn)
}

func (d *DB) adminMutation(ctx context.Context, adminID, tokenHash string, now int64, refuseUpdating bool, fn func(tx *sql.Tx) error) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		if err := AssertSession(ctx, tx, adminID, tokenHash, now); err != nil {
			return err
		}
		var role string
		if err := tx.QueryRowContext(ctx, "SELECT role FROM users WHERE id = ?", adminID).Scan(&role); err != nil {
			return err
		}
		if Role(role) != RoleAdmin {
			return ErrNotAdmin
		}
		if refuseUpdating {
			if err := RefuseWhileUpdating(ctx, tx); err != nil {
				return err
			}
		}
		return fn(tx)
	})
}

// ErrLudockUpdating refuses a change while Ludock updates itself.
var ErrLudockUpdating = apperr.New("LUDOCK_UPDATING", 409, "Ludock is updating itself. Try again in a minute, once it is back.")

// RefuseWhileUpdating refuses while Ludock's update is in progress: putting
// the old version back restores the data as the update copied it, which
// would undo the change.
func RefuseWhileUpdating(ctx context.Context, tx *sql.Tx) error {
	var updating bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM settings WHERE key = 'ludock.update' AND json_extract(value_json, '$.state') = 'updating')").Scan(&updating); err != nil {
		return err
	}
	if updating {
		return ErrLudockUpdating
	}
	return nil
}

// ErrNotAdmin rejects a principal that is no longer an administrator.
var ErrNotAdmin = errors.New("administrator permission required")

// RemovesLastAdmin reports whether changing target would leave no enabled
// administrator who can sign in. Invited administrators without a password
// don't count: their link may never be used.
func RemovesLastAdmin(ctx context.Context, tx *sql.Tx, targetID string, role Role, disabled bool) (bool, error) {
	var currentRole string
	var currentDisabled int
	var hasPassword bool
	if err := tx.QueryRowContext(ctx, "SELECT role, disabled, password_hash != '' FROM users WHERE id = ?", targetID).
		Scan(&currentRole, &currentDisabled, &hasPassword); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrUserNotFound
		}
		return false, err
	}
	if Role(currentRole) != RoleAdmin || currentDisabled == 1 || !hasPassword || (role == RoleAdmin && !disabled) {
		return false, nil
	}
	var count int
	err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0 AND password_hash != ''").Scan(&count)
	return count <= 1, err
}
