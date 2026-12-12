// Package gormstore implements store.Store with GORM for SQLite (pure
// Go, via modernc) and PostgreSQL (pgx).
//
// Schema is managed by hand-written, versioned Atlas migrations
// (migrations/<dialect>), applied separately by the Atlas CLI. The
// implementation uses dedicated row structs so the domain types in
// internal/store stay free of ORM tags. Errors are mapped: gorm.ErrRecordNotFound → ErrNotFound,
// unique violations → ErrConflict.
package gormstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	gormsqlite "github.com/glebarez/sqlite"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	glogger "gorm.io/gorm/logger"

	"calcside/internal/store"
	"calcside/internal/types"
)

func init() {
	for _, d := range []types.StoreDriver{types.DriverSQLite, types.DriverPostgres} {
		store.RegisterDriverWithOptions(d, func(ctx context.Context, dsn string, opts store.PoolConfig) (store.Store, error) {
			return openWithOptions(ctx, d, dsn, opts)
		})
	}
}

// sqlDB wraps *gorm.DB and implements store.Store; it is dialect
// neutral beyond the dialector chosen in open.
type sqlDB struct {
	g *gorm.DB
}

func isSQLiteDB(db *gorm.DB) bool {
	return db != nil && db.Dialector != nil && db.Dialector.Name() == "sqlite"
}

func open(ctx context.Context, driver types.StoreDriver, dsn string) (store.Store, error) {
	return openWithOptions(ctx, driver, dsn, store.DefaultPoolConfig(driver))
}

func openWithOptions(_ context.Context, driver types.StoreDriver, dsn string, opts store.PoolConfig) (store.Store, error) {
	if err := opts.Validate(false); err != nil {
		return nil, fmt.Errorf("gormstore: %w", err)
	}
	var dialector gorm.Dialector
	switch driver {
	case types.DriverSQLite:
		// modernc.org/sqlite conn string: `_pragma=` options.
		conn := dsn
		if strings.Contains(dsn, "?") {
			conn += "&"
		} else {
			conn += "?"
		}
		conn += "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
		dialector = gormsqlite.Open(conn)
	case types.DriverPostgres:
		dialector = gormpostgres.New(gormpostgres.Config{
			DSN:                  dsn,
			PreferSimpleProtocol: opts.SimpleProtocol,
		})
	default:
		return nil, fmt.Errorf("gormstore: unsupported driver %q", driver)
	}
	g, err := gorm.Open(dialector, &gorm.Config{
		TranslateError: true,
		Logger: glogger.New(log.New(os.Stderr, "", log.LstdFlags), glogger.Config{
			LogLevel: glogger.Warn, SlowThreshold: 200 * time.Millisecond, ParameterizedQueries: true,
		}),
	})
	if err != nil {
		return nil, fmt.Errorf("gormstore: %w", err)
	}
	rawDB, err := g.DB()
	if err != nil {
		return nil, fmt.Errorf("gormstore: db handle: %w", err)
	}
	if opts.MaxOpenConns > 0 {
		rawDB.SetMaxOpenConns(opts.MaxOpenConns)
	}
	rawDB.SetMaxIdleConns(opts.MaxIdleConns)
	rawDB.SetConnMaxLifetime(opts.ConnMaxLifetime)
	rawDB.SetConnMaxIdleTime(opts.ConnMaxIdleTime)
	return &sqlDB{g: g}, nil
}

func (d *sqlDB) Close() error {
	db, err := d.g.DB()
	if err != nil {
		return err
	}
	return db.Close()
}

// Ping verifies database connectivity for /readyz probes.
func (d *sqlDB) Ping(ctx context.Context) error {
	db, err := d.g.DB()
	if err != nil {
		return err
	}
	return db.PingContext(ctx)
}

// PoolStats returns underlying database/sql pool telemetry for Prometheus metrics.
func (d *sqlDB) PoolStats() (sql.DBStats, bool) {
	db, err := d.g.DB()
	if err != nil {
		return sql.DBStats{}, false
	}
	return db.Stats(), true
}

func mapNotFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return store.ErrNotFound
	}
	return err
}

func isConflict(err error) bool {
	return errors.Is(err, gorm.ErrDuplicatedKey) ||
		(err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed"))
}

func mapWriteErr(err error) error {
	if isConflict(err) {
		return store.ErrConflict
	}
	return err
}

// col builds a SET assignment for .Set(...).Update, used where a struct
// update would skip zero values (e.g. writing NULL into ended_at).
func col(name string, v any) clause.Assignment {
	return clause.Assignment{Column: clause.Column{Name: name}, Value: v}
}

// --- row structs ---

type userRow struct {
	ID              string `gorm:"primaryKey"`
	Email           string `gorm:"uniqueIndex"`
	Name            string
	GoogleSub       string
	IsAdmin         bool
	Username        *string
	PasswordHash    string
	SuspendedAt     *time.Time `gorm:"->"`
	SuspendedReason string     `gorm:"->"`
	CreatedAt       time.Time
	LastLoginAt     time.Time
}

func (userRow) TableName() string { return "users" }

func (u userRow) toStore() *store.User {
	user := &store.User{
		ID: u.ID, Email: u.Email, Name: u.Name, GoogleSub: u.GoogleSub, IsAdmin: u.IsAdmin,
		PasswordHash: u.PasswordHash, SuspendedReason: u.SuspendedReason,
		CreatedAt: u.CreatedAt.UTC(), LastLoginAt: u.LastLoginAt.UTC(),
	}
	if u.Username != nil {
		user.Username = *u.Username
	}
	if u.SuspendedAt != nil {
		t := u.SuspendedAt.UTC()
		user.SuspendedAt = &t
	}
	return user
}

type workspaceRow struct {
	ID              string `gorm:"primaryKey"`
	Name            string
	Personal        bool
	SuspendedAt     *time.Time `gorm:"->"`
	SuspendedReason string     `gorm:"->"`
	CreatedAt       time.Time
}

func (workspaceRow) TableName() string { return "workspaces" }

func (w workspaceRow) toStore() *store.Workspace {
	out := &store.Workspace{
		ID: w.ID, Name: w.Name, Personal: w.Personal,
		SuspendedReason: w.SuspendedReason, CreatedAt: w.CreatedAt.UTC(),
	}
	if w.SuspendedAt != nil {
		t := w.SuspendedAt.UTC()
		out.SuspendedAt = &t
	}
	return out
}

type memberRow struct {
	WorkspaceID string `gorm:"primaryKey"`
	UserID      string `gorm:"primaryKey;index:idx_members_user"`
	Role        string
}

func (memberRow) TableName() string { return "members" }

type shareRow struct {
	WorkspaceID string `gorm:"index:idx_shares_ws_instance_user"`
	InstanceID  string `gorm:"primaryKey"`
	UserID      string `gorm:"primaryKey;index:idx_shares_user"`
	Role        string
	CreatedBy   string
	CreatedAt   time.Time
}

func (shareRow) TableName() string { return "shares" }

type changeRow struct {
	ID          string `gorm:"primaryKey"`
	WorkspaceID string `gorm:"index:idx_changes_workspace"`
	ByUserID    string
	Change      string
	UserID      string
	InstanceID  string
	Role        string
	CreatedAt   time.Time
}

func (changeRow) TableName() string { return "workspace_changes" }

type keyRow struct {
	ID           string `gorm:"primaryKey"`
	UserID       string
	Name         string
	Prefix       string
	Hash         string `gorm:"uniqueIndex"`
	CreatedAt    time.Time
	LastUsedAt   *time.Time
	ExpiresAt    *time.Time
	RevokedAt    *time.Time
	Spec         *string
	MaxInstances int
	WorkspaceID  string
	ViewOnly     bool
	Develop      bool
	ACL          *string
	BoundID      string `gorm:"index"`
}

func (keyRow) TableName() string { return "api_keys" }

func (k keyRow) toStore() *store.APIKey {
	var spec []byte
	if k.Spec != nil && *k.Spec != "" {
		spec = []byte(*k.Spec)
	}
	out := &store.APIKey{
		ID: k.ID, UserID: k.UserID, Name: k.Name, Prefix: k.Prefix, Hash: k.Hash,
		CreatedAt: k.CreatedAt.UTC(), LastUsedAt: k.LastUsedAt,
		ExpiresAt: k.ExpiresAt, RevokedAt: k.RevokedAt,
		Spec: spec, MaxInstances: k.MaxInstances, WorkspaceID: k.WorkspaceID,
		ViewOnly: k.ViewOnly, Develop: k.Develop, BoundID: k.BoundID,
	}
	if k.ACL != nil && *k.ACL != "" {
		_ = json.Unmarshal([]byte(*k.ACL), &out.ACL)
	}
	utcPtr := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		u := t.UTC()
		return &u
	}
	out.LastUsedAt, out.ExpiresAt, out.RevokedAt =
		utcPtr(k.LastUsedAt), utcPtr(k.ExpiresAt), utcPtr(k.RevokedAt)
	return out
}

type sessionRow struct {
	Hash      string `gorm:"primaryKey"`
	UserID    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

func (sessionRow) TableName() string { return "sessions" }

type instanceRow struct {
	ID           string `gorm:"primaryKey"`
	UserID       string `gorm:"index:idx_instances_user_status"`
	Spec         []byte
	Labels       map[string]string `gorm:"serializer:json"`
	Status       string            `gorm:"index:idx_instances_user_status"`
	CreatedAt    time.Time
	LastActiveAt time.Time
	ExpiresAt    time.Time
	EndedAt      *time.Time
	NodeID       string `gorm:"index:idx_instances_node"`
	LeaseEpoch   int64
	KeyID        string `gorm:"index"`
	WorkspaceID  string `gorm:"index"`

	Incarnation int64
	RestoredAt  *time.Time
	NotebookRev int64
	RunSeq      int64
	Drift       int64
	OpToken     string `gorm:"index"`
	OpExpiresAt *time.Time
}

func (instanceRow) TableName() string { return "instances" }

func (r instanceRow) toStore() *store.Instance {
	in := &store.Instance{
		ID: r.ID, UserID: r.UserID, Spec: r.Spec, Labels: r.Labels,
		Status:       types.InstanceStatus(r.Status),
		CreatedAt:    r.CreatedAt.UTC(),
		LastActiveAt: r.LastActiveAt.UTC(),
		ExpiresAt:    r.ExpiresAt.UTC(),
		NodeID:       r.NodeID,
		LeaseEpoch:   r.LeaseEpoch,
		KeyID:        r.KeyID,
		WorkspaceID:  r.WorkspaceID,
	}
	if in.Labels == nil {
		in.Labels = map[string]string{}
	}
	if r.EndedAt != nil {
		e := r.EndedAt.UTC()
		in.EndedAt = &e
	}
	in.Incarnation = r.Incarnation
	in.NotebookRev = r.NotebookRev
	in.RunSeq = r.RunSeq
	in.Drift = r.Drift
	in.OpToken = r.OpToken
	if r.RestoredAt != nil {
		t := r.RestoredAt.UTC()
		in.RestoredAt = &t
	}
	if r.OpExpiresAt != nil {
		t := r.OpExpiresAt.UTC()
		in.OpExpiresAt = &t
	}
	return in
}

type execRow struct {
	ID              string `gorm:"primaryKey"`
	WorkspaceID     string `gorm:"index:idx_executions_ws_id"`
	InstanceID      string `gorm:"index:idx_executions_instance_created"`
	UserID          string
	CodeSHA256      string
	CodeSnippet     string
	Code            string
	Status          string
	ErrorType       string
	DurationMs      int64
	Steps           int64
	OutputBytes     int64
	Via             string
	Output          string
	OutputTruncated bool
	ErrorMessage    string
	ErrorBacktrace  string
	Displays        string
	DisplayCount    int64
	CreatedAt       time.Time `gorm:"index:idx_executions_instance_created"`
	SectionName     string
	Incarnation     int64
}

func (execRow) TableName() string { return "executions" }

func displaysBytes(s string) []byte {
	if s == "" {
		return nil
	}
	return []byte(s)
}

func (r execRow) toStore() *store.Execution {
	return &store.Execution{
		ID: r.ID, WorkspaceID: r.WorkspaceID, InstanceID: r.InstanceID, UserID: r.UserID,
		CodeSHA256: r.CodeSHA256, CodeSnippet: r.CodeSnippet, Code: r.Code,
		Status:          types.ExecStatus(r.Status),
		ErrorType:       types.ExecErrorType(r.ErrorType),
		DurationMs:      r.DurationMs,
		Steps:           uint64(r.Steps),
		OutputBytes:     r.OutputBytes,
		Via:             types.AuthKind(r.Via),
		Output:          r.Output,
		OutputTruncated: r.OutputTruncated,
		ErrorMessage:    r.ErrorMessage,
		ErrorBacktrace:  r.ErrorBacktrace,
		Displays:        displaysBytes(r.Displays),
		DisplayCount:    int(r.DisplayCount),
		CreatedAt:       r.CreatedAt.UTC(),
		SectionName:     r.SectionName,
		Incarnation:     r.Incarnation,
	}
}

type auditRow struct {
	ID          string    `gorm:"primaryKey"`
	Ts          time.Time `gorm:"index:idx_audit_user_ts"`
	UserID      string    `gorm:"index:idx_audit_user_ts"`
	InstanceID  string    `gorm:"index"`
	WorkspaceID string    `gorm:"index:idx_audit_ws_ts"`
	ExecID      string
	Capability  string
	Op          string
	Args        string
	Phase       string
	Decision    string
	Reason      string
	Error       string
	DurationMs  int64
}

func (auditRow) TableName() string { return "audit_events" }

func (r auditRow) toStore() *store.AuditEvent {
	return &store.AuditEvent{
		ID: r.ID, Ts: r.Ts.UTC(), UserID: r.UserID, InstanceID: r.InstanceID,
		WorkspaceID: r.WorkspaceID,
		ExecID:      r.ExecID,
		Capability:  types.CapabilityName(r.Capability), Op: types.Op(r.Op),
		Args: r.Args, Phase: types.Phase(r.Phase),
		Decision: types.Decision(r.Decision), Reason: r.Reason,
		Error: r.Error, DurationMs: r.DurationMs,
	}
}

type policyRow struct {
	ID          string `gorm:"primaryKey"`
	UserID      string
	WorkspaceID string `gorm:"uniqueIndex:idx_policies_workspace_name"`
	Name        string `gorm:"uniqueIndex:idx_policies_workspace_name"`
	Rego        string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (policyRow) TableName() string { return "policies" }

func (r policyRow) toStore() *store.Policy {
	return &store.Policy{
		ID: r.ID, UserID: r.UserID, WorkspaceID: r.WorkspaceID, Name: r.Name, Rego: r.Rego,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

type llmProviderRow struct {
	ID          string `gorm:"primaryKey"`
	UserID      string
	WorkspaceID string `gorm:"uniqueIndex:idx_llm_providers_workspace_name"`
	Name        string `gorm:"uniqueIndex:idx_llm_providers_workspace_name"`
	Source      string
	Sum         string
	Models      []string `gorm:"serializer:json"`
	Config      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (llmProviderRow) TableName() string { return "llm_providers" }

func (r llmProviderRow) toStore() *store.LLMProvider {
	return &store.LLMProvider{
		ID: r.ID, UserID: r.UserID, WorkspaceID: r.WorkspaceID, Name: r.Name,
		Source: r.Source, Sum: r.Sum, Models: r.Models, Config: json.RawMessage(r.Config),
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
}

type secretRow struct {
	ID             string `gorm:"primaryKey"`
	UserID         string
	WorkspaceID    string `gorm:"uniqueIndex:idx_secrets_workspace_name"`
	Name           string `gorm:"uniqueIndex:idx_secrets_workspace_name"`
	Ciphertext     []byte
	AllowedDomains []string `gorm:"serializer:json"`
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (secretRow) TableName() string { return "secrets" }

func (r secretRow) toStore() *store.Secret {
	s := &store.Secret{
		ID: r.ID, UserID: r.UserID, WorkspaceID: r.WorkspaceID, Name: r.Name, Ciphertext: r.Ciphertext,
		AllowedDomains: r.AllowedDomains,
		CreatedAt:      r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
	if s.AllowedDomains == nil {
		s.AllowedDomains = []string{}
	}
	return s
}

// --- users ---

func (d *sqlDB) UpsertUserByEmail(ctx context.Context, email, name, googleSub string) (*store.User, error) {
	now := time.Now().UTC()
	err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, rerr := gorm.G[userRow](tx).Where("email = ?", email).Take(ctx)
		switch {
		case errors.Is(rerr, gorm.ErrRecordNotFound):
			row = userRow{
				ID: store.NewID(store.PrefixUser), Email: email,
				Name: name, GoogleSub: googleSub,
				CreatedAt: now, LastLoginAt: now,
			}
			if err := gorm.G[userRow](tx).Create(ctx, &row); err != nil {
				return err
			}
			return createPersonalWorkspace(ctx, tx, row.toStore(), now)
		case rerr != nil:
			return rerr
		default:
			_, err := gorm.G[userRow](tx).Where("id = ?", row.ID).Updates(ctx, userRow{
				Name: name, GoogleSub: googleSub, LastLoginAt: now,
			})
			return err
		}
	})
	if err != nil {
		return nil, err
	}
	row, err := gorm.G[userRow](d.g).Where("email = ?", email).Take(ctx)
	if err != nil {
		return nil, err
	}
	return row.toStore(), nil
}

func (d *sqlDB) BootstrapAdminUser(ctx context.Context, username, email, passwordHash string) (*store.User, error) {
	now := time.Now().UTC()
	row := userRow{
		ID: store.NewID(store.PrefixUser), Email: email, Name: username, IsAdmin: true,
		Username: &username, PasswordHash: passwordHash, CreatedAt: now, LastLoginAt: now,
	}
	if err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := gorm.G[userRow](tx, clause.OnConflict{
			Columns: []clause.Column{{Name: "email"}},
			DoUpdates: clause.Set{
				col("username", username), col("password_hash", passwordHash), col("is_admin", true),
				col("name", username), col("last_login_at", now),
			},
			Where: clause.Where{Exprs: []clause.Expression{
				clause.Eq{Column: clause.Column{Table: "users", Name: "password_hash"}, Value: ""},
			}},
		}).Create(ctx, &row); err != nil {
			return mapWriteErr(err)
		}
		// The workspace may already exist (the row was updated, not
		// inserted); only create it on first bootstrap.
		n, err := gorm.G[workspaceRow](tx).Where("id = ?", store.PersonalWorkspaceID(row.ID)).Count(ctx, "*")
		if err != nil || n > 0 {
			return err
		}
		return createPersonalWorkspace(ctx, tx, row.toStore(), now)
	}); err != nil {
		return nil, err
	}
	row, err := gorm.G[userRow](d.g).Where("email = ?", email).Take(ctx)
	if err != nil {
		return nil, err
	}
	return row.toStore(), nil
}

func (d *sqlDB) GetUserByUsername(ctx context.Context, username string) (*store.User, error) {
	row, err := gorm.G[userRow](d.g).Where("username = ?", username).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) HasPasswordUsers(ctx context.Context) (bool, error) {
	n, err := gorm.G[userRow](d.g).Where("password_hash <> ''").Count(ctx, "*")
	return n > 0, err
}

func (d *sqlDB) UpdateUserPassword(ctx context.Context, userID, oldHash, newHash string) error {
	return d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		n, err := gorm.G[userRow](tx).Where("id = ? AND password_hash = ? AND password_hash <> ''", userID, oldHash).
			Update(ctx, "password_hash", newHash)
		if err != nil {
			return err
		}
		if n == 0 {
			return store.ErrConflict
		}
		_, err = gorm.G[sessionRow](tx).Where("user_id = ?", userID).Delete(ctx)
		return err
	})
}

func (d *sqlDB) GetUser(ctx context.Context, id string) (*store.User, error) {
	row, err := gorm.G[userRow](d.g).Where("id = ?", id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

// --- api keys ---

func (d *sqlDB) CreateAPIKey(ctx context.Context, k *store.APIKey) error {
	if err := requireWorkspaceID(k.WorkspaceID); err != nil {
		return err
	}
	if k.ID == "" {
		k.ID = store.NewID(store.PrefixAPIKey)
	}
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	var aclPtr *string
	if !k.ACL.Empty() {
		if acl, err := json.Marshal(k.ACL); err == nil && len(acl) > 0 {
			s := string(acl)
			aclPtr = &s
		}
	}
	var specPtr *string
	if len(k.Spec) > 0 {
		s := string(k.Spec)
		specPtr = &s
	}
	row := keyRow{
		ID: k.ID, UserID: k.UserID, Name: k.Name, Prefix: k.Prefix, Hash: k.Hash,
		ViewOnly: k.ViewOnly, Develop: k.Develop, ACL: aclPtr,
		CreatedAt: k.CreatedAt.UTC(), LastUsedAt: k.LastUsedAt,
		ExpiresAt: k.ExpiresAt, RevokedAt: k.RevokedAt,
		Spec: specPtr, MaxInstances: k.MaxInstances, WorkspaceID: k.WorkspaceID,
		BoundID: k.BoundID,
	}
	return mapWriteErr(gorm.G[keyRow](d.g).Create(ctx, &row))
}

func (d *sqlDB) ListAPIKeys(ctx context.Context, workspaceID string) ([]*store.APIKey, error) {
	rows, err := gorm.G[keyRow](d.g).Where("workspace_id = ?", workspaceID).
		Order("created_at").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.APIKey, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) GetAPIKeyByHash(ctx context.Context, hash string) (*store.APIKey, error) {
	row, err := gorm.G[keyRow](d.g).Where("hash = ?", hash).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) GetAPIKey(ctx context.Context, workspaceID, id string) (*store.APIKey, error) {
	if workspaceID == "" {
		return nil, store.ErrNotFound
	}
	row, err := gorm.G[keyRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) RevokeAPIKey(ctx context.Context, workspaceID, userID, id string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	n, err := gorm.G[keyRow](d.g).
		Where("workspace_id = ? AND id = ? AND user_id = ? AND revoked_at IS NULL", workspaceID, id, userID).
		Update(ctx, "revoked_at", time.Now().UTC())
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) TouchAPIKey(ctx context.Context, id string, at time.Time) error {
	// Monotonic guard: out-of-order flushes from different API replicas
	// must never move last_used_at backwards.
	_, err := gorm.G[keyRow](d.g).
		Where("id = ? AND (last_used_at IS NULL OR last_used_at < ?)", id, at.UTC()).
		Update(ctx, "last_used_at", at.UTC())
	return err
}

// --- sessions ---

func (d *sqlDB) CreateSession(ctx context.Context, s *store.Session) error {
	return gorm.G[sessionRow](d.g).Create(ctx, &sessionRow{
		Hash: s.Hash, UserID: s.UserID,
		CreatedAt: s.CreatedAt.UTC(), ExpiresAt: s.ExpiresAt.UTC(),
	})
}

func (d *sqlDB) CreatePasswordSession(ctx context.Context, s *store.Session, passwordHash string) error {
	return d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		n, err := gorm.G[userRow](tx).Where("id = ? AND password_hash = ? AND password_hash <> ''", s.UserID, passwordHash).
			Update(ctx, "last_login_at", s.CreatedAt.UTC())
		if err != nil {
			return err
		}
		if n == 0 {
			return store.ErrConflict
		}
		return (&sqlDB{g: tx}).CreateSession(ctx, s)
	})
}

func (d *sqlDB) GetSession(ctx context.Context, hash string) (*store.Session, error) {
	row, err := gorm.G[sessionRow](d.g).Where("hash = ?", hash).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return &store.Session{
		Hash: row.Hash, UserID: row.UserID,
		CreatedAt: row.CreatedAt.UTC(), ExpiresAt: row.ExpiresAt.UTC(),
	}, nil
}

func (d *sqlDB) DeleteSession(ctx context.Context, hash string) error {
	_, err := gorm.G[sessionRow](d.g).Where("hash = ?", hash).Delete(ctx)
	return err
}

func (d *sqlDB) DeleteExpiredSessions(ctx context.Context) (int, error) {
	return gorm.G[sessionRow](d.g).Where("expires_at < ?", time.Now().UTC()).Delete(ctx)
}

// --- instances ---

// requireWorkspaceID rejects rows written before workspace backfill.
func requireWorkspaceID(ws string) error {
	if ws == "" {
		return errors.New("gormstore: WorkspaceID required")
	}
	return nil
}

func (d *sqlDB) CreateInstance(ctx context.Context, in *store.Instance) error {
	if err := requireWorkspaceID(in.WorkspaceID); err != nil {
		return err
	}
	if !in.Status.Valid() {
		return fmt.Errorf("gormstore: invalid instance status %q", in.Status)
	}
	if in.ID == "" {
		in.ID = store.NewID(store.PrefixInstance)
	}
	labels := in.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	incarnation := in.Incarnation
	if incarnation == 0 {
		incarnation = 1
	}
	return gorm.G[instanceRow](d.g).Create(ctx, &instanceRow{
		ID: in.ID, UserID: in.UserID, Spec: []byte(in.Spec), Labels: labels,
		Status:    string(in.Status),
		CreatedAt: in.CreatedAt.UTC(), LastActiveAt: in.LastActiveAt.UTC(),
		ExpiresAt: in.ExpiresAt.UTC(), EndedAt: in.EndedAt,
		NodeID: in.NodeID, LeaseEpoch: in.LeaseEpoch, KeyID: in.KeyID,
		WorkspaceID: in.WorkspaceID,
		Incarnation: incarnation, RestoredAt: in.RestoredAt,
		NotebookRev: in.NotebookRev, RunSeq: in.RunSeq, Drift: in.Drift,
		OpToken: in.OpToken, OpExpiresAt: in.OpExpiresAt,
	})
}

func (d *sqlDB) GetInstance(ctx context.Context, workspaceID, id string) (*store.Instance, error) {
	if workspaceID == "" {
		return nil, store.ErrNotFound
	}
	row, err := gorm.G[instanceRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListInstances(ctx context.Context, f store.InstanceFilter) ([]*store.Instance, error) {
	q := gorm.G[instanceRow](d.g).Where("workspace_id = ?", f.WorkspaceID).Order("created_at DESC")
	if f.UserID != "" {
		q = q.Where("user_id = ?", f.UserID)
	}
	if f.Status != "" {
		q = q.Where("status = ?", string(f.Status))
	}
	if f.KeyID != "" {
		q = q.Where("key_id = ?", f.KeyID)
	}
	if f.KeyInstanceID != "" {
		q = q.Where("id = ?", f.KeyInstanceID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = store.DefaultInstanceListLimit
	}
	if limit > store.MaxInstanceListLimit {
		limit = store.MaxInstanceListLimit
	}
	q = q.Limit(limit)
	if f.Offset > 0 {
		q = q.Offset(f.Offset)
	}
	rows, err := q.Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Instance, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) ListExpiredInstances(ctx context.Context, before time.Time, limit int) ([]*store.Instance, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := gorm.G[instanceRow](d.g).
		Where("status IN ?", []string{string(types.InstanceRunning), string(types.InstanceLost)}).
		Where("expires_at <= ?", before.UTC()).
		Order("expires_at ASC").
		Limit(limit).
		Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Instance, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) UpdateInstance(ctx context.Context, in *store.Instance) error {
	if !in.Status.Valid() {
		return fmt.Errorf("gormstore: invalid instance status %q", in.Status)
	}
	labels := in.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	lj, err := json.Marshal(labels)
	if err != nil {
		return err
	}
	if in.WorkspaceID == "" {
		return store.ErrNotFound
	}
	n, err := gorm.G[instanceRow](d.g).Where("workspace_id = ? AND id = ?", in.WorkspaceID, in.ID).Set(
		col("labels", string(lj)),
		col("status", string(in.Status)),
		col("last_active_at", in.LastActiveAt.UTC()),
		col("expires_at", in.ExpiresAt.UTC()),
		col("ended_at", in.EndedAt),
	).Update(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) SettleInstance(ctx context.Context, id string, status types.InstanceStatus, endedAt time.Time) error {
	if !status.Valid() {
		return fmt.Errorf("gormstore: invalid instance status %q", status)
	}
	_, err := gorm.G[instanceRow](d.g).Where("id = ?", id).Set(
		col("status", string(status)),
		col("ended_at", endedAt.UTC()),
		col("op_token", ""),
		col("op_expires_at", nil),
	).Update(ctx)
	return err
}

func (d *sqlDB) MarkRunningAsLostForNode(ctx context.Context, nodeID string) (int, error) {
	return gorm.G[instanceRow](d.g).
		Where("status = ? AND (node_id = ? OR node_id = '')", string(types.InstanceRunning), nodeID).
		Set(
			col("status", string(types.InstanceLost)),
			col("ended_at", time.Now().UTC()),
		).Update(ctx)
}

func (d *sqlDB) BindInstance(ctx context.Context, id, nodeID string) (int64, bool, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND status = ? AND (node_id = '' OR node_id = ?)",
			id, string(types.InstanceRunning), nodeID).
		Set(
			col("node_id", nodeID),
			col("lease_epoch", gorm.Expr("lease_epoch + 1")),
		).Update(ctx)
	if err != nil || n == 0 {
		return 0, false, err
	}
	row, err := gorm.G[instanceRow](d.g).Select("lease_epoch").Where("id = ?", id).Take(ctx)
	if err != nil {
		return 0, false, mapNotFound(err)
	}
	return row.LeaseEpoch, true, nil
}

func (d *sqlDB) ReleaseInstance(ctx context.Context, id, nodeID string, epoch int64) (bool, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND node_id = ? AND lease_epoch = ?", id, nodeID, epoch).
		Set(col("node_id", "")).Update(ctx)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// --- instance operation lease + notebook (EP-0022) ---

func (d *sqlDB) ClaimInstanceOp(ctx context.Context, id, token string, ttl time.Duration, allowed ...types.InstanceStatus) (*store.Instance, error) {
	now := time.Now().UTC()
	statuses := make([]string, 0, len(allowed))
	for _, s := range allowed {
		statuses = append(statuses, string(s))
	}
	q := gorm.G[instanceRow](d.g).
		Where("id = ?", id).
		Where("(op_expires_at IS NULL OR op_expires_at <= ?)", now).
		// An elapsed TTL can never be claimed: no op may renew an
		// expired row back to life before the reaper settles it.
		Where("expires_at > ?", now)
	if len(statuses) > 0 {
		q = q.Where("status IN ?", statuses)
	}
	n, err := q.Set(
		col("op_token", token),
		col("op_expires_at", now.Add(ttl)),
	).Update(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		// Distinguish missing row, a live lease held by another op,
		// and a status/expiry that forbids the claim.
		row, gerr := gorm.G[instanceRow](d.g).Where("id = ?", id).Take(ctx)
		if gerr != nil {
			return nil, mapNotFound(gerr)
		}
		if row.OpExpiresAt != nil && row.OpExpiresAt.UTC().After(now) {
			return nil, store.ErrConflict
		}
		ok := true
		if len(statuses) > 0 {
			ok = slices.Contains(statuses, row.Status)
		}
		if !ok || !row.ExpiresAt.UTC().After(now) {
			return nil, store.ErrNotClaimable
		}
		return nil, store.ErrConflict
	}
	row, err := gorm.G[instanceRow](d.g).Where("id = ? AND op_token = ?", id, token).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) RefreshInstanceOp(ctx context.Context, id, token string, ttl time.Duration) (bool, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND op_token = ? AND status = ?", id, token, string(types.InstanceRunning)).
		Set(col("op_expires_at", time.Now().UTC().Add(ttl))).Update(ctx)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (d *sqlDB) ReleaseInstanceOp(ctx context.Context, id, token string) error {
	_, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND op_token = ?", id, token).
		Set(col("op_token", ""), col("op_expires_at", nil)).Update(ctx)
	return err
}

func (d *sqlDB) MarkInstanceLost(ctx context.Context, id, token string, endedAt time.Time) (bool, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND op_token = ? AND status = ?", id, token, string(types.InstanceRunning)).
		Set(
			col("status", string(types.InstanceLost)),
			col("ended_at", endedAt.UTC()),
		).Update(ctx)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (d *sqlDB) TouchInstanceLive(ctx context.Context, id, token string, lastActive, expiresAt time.Time, driftDelta int64) (bool, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND op_token = ? AND status = ?", id, token, string(types.InstanceRunning)).
		Set(
			col("last_active_at", lastActive.UTC()),
			col("expires_at", expiresAt.UTC()),
			col("drift", gorm.Expr("drift + ?", driftDelta)),
		).Update(ctx)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (d *sqlDB) BumpRunSeq(ctx context.Context, id, token string) (int64, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND op_token = ? AND status = ?", id, token, string(types.InstanceRunning)).
		Set(col("run_seq", gorm.Expr("run_seq + 1"))).Update(ctx)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, store.ErrConflict
	}
	row, err := gorm.G[instanceRow](d.g).Select("run_seq").Where("id = ?", id).Take(ctx)
	if err != nil {
		return 0, mapNotFound(err)
	}
	return row.RunSeq, nil
}

func (d *sqlDB) CommitRestore(ctx context.Context, id, token, nodeID string, epoch, incarnation int64, restoredAt time.Time) (bool, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND op_token = ? AND status = ?", id, token, string(types.InstanceLost)).
		Where("expires_at > ?", time.Now().UTC()).
		Set(
			col("status", string(types.InstanceRunning)),
			col("node_id", nodeID),
			col("lease_epoch", epoch),
			col("incarnation", incarnation),
			col("restored_at", restoredAt.UTC()),
			col("drift", 0),
			col("ended_at", nil),
			col("op_token", ""),
			col("op_expires_at", nil),
		).Update(ctx)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (d *sqlDB) ClearRestoreBinding(ctx context.Context, id, token string) error {
	_, err := gorm.G[instanceRow](d.g).
		Where("id = ? AND op_token = ? AND status = ?", id, token, string(types.InstanceLost)).
		Set(col("op_token", ""), col("op_expires_at", nil)).Update(ctx)
	return err
}

// --- notebook sections ---

type notebookSectionRow struct {
	InstanceID      string `gorm:"primaryKey"`
	Name            string `gorm:"primaryKey"`
	Position        int64
	Description     string
	Code            string
	CodeSHA256      string
	Rerun           string
	Defines         []string `gorm:"serializer:json"`
	Uses            []string `gorm:"serializer:json"`
	Effects         []string `gorm:"serializer:json"`
	DependsOn       []string `gorm:"serializer:json"`
	LastExecID      string
	LastIncarnation int64
	LastRunSeq      int64
	LastStatus      string
	LastCodeSHA256  string
	LastRunAt       *time.Time
	SucceededBefore bool
	CreatedBy       string
	UpdatedBy       string
	EditedAt        time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (notebookSectionRow) TableName() string { return "notebook_sections" }

func (r notebookSectionRow) toStore() *store.NotebookSection {
	s := &store.NotebookSection{
		InstanceID: r.InstanceID, Name: r.Name, Position: r.Position,
		Description: r.Description, Code: r.Code, CodeSHA256: r.CodeSHA256,
		Rerun: r.Rerun, Defines: r.Defines, Uses: r.Uses, Effects: r.Effects,
		DependsOn:  r.DependsOn,
		LastExecID: r.LastExecID, LastIncarnation: r.LastIncarnation,
		LastRunSeq: r.LastRunSeq, LastStatus: r.LastStatus,
		LastCodeSHA256:  r.LastCodeSHA256,
		SucceededBefore: r.SucceededBefore,
		CreatedBy:       r.CreatedBy, UpdatedBy: r.UpdatedBy,
		EditedAt: r.EditedAt.UTC(), CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
	if r.LastRunAt != nil {
		t := r.LastRunAt.UTC()
		s.LastRunAt = &t
	}
	if s.Defines == nil {
		s.Defines = []string{}
	}
	if s.Uses == nil {
		s.Uses = []string{}
	}
	if s.Effects == nil {
		s.Effects = []string{}
	}
	if s.DependsOn == nil {
		s.DependsOn = []string{}
	}
	return s
}

func sectionRowOf(s *store.NotebookSection) notebookSectionRow {
	// JSON list columns are NOT NULL: a nil slice must serialize as
	// [] rather than SQL NULL.
	defs, uses, effects, deps := s.Defines, s.Uses, s.Effects, s.DependsOn
	if defs == nil {
		defs = []string{}
	}
	if uses == nil {
		uses = []string{}
	}
	if effects == nil {
		effects = []string{}
	}
	if deps == nil {
		deps = []string{}
	}
	return notebookSectionRow{
		InstanceID: s.InstanceID, Name: s.Name, Position: s.Position,
		Description: s.Description, Code: s.Code, CodeSHA256: s.CodeSHA256,
		Rerun: s.Rerun, Defines: defs, Uses: uses, Effects: effects,
		DependsOn:  deps,
		LastExecID: s.LastExecID, LastIncarnation: s.LastIncarnation,
		LastRunSeq: s.LastRunSeq, LastStatus: s.LastStatus,
		LastCodeSHA256: s.LastCodeSHA256, LastRunAt: s.LastRunAt,
		SucceededBefore: s.SucceededBefore,
		CreatedBy:       s.CreatedBy, UpdatedBy: s.UpdatedBy,
		EditedAt: s.EditedAt.UTC(), CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC(),
	}
}

func (d *sqlDB) GetNotebookSection(ctx context.Context, instanceID, name string) (*store.NotebookSection, error) {
	row, err := gorm.G[notebookSectionRow](d.g).
		Where("instance_id = ? AND name = ?", instanceID, name).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListNotebookSections(ctx context.Context, instanceID string) ([]*store.NotebookSection, error) {
	rows, err := gorm.G[notebookSectionRow](d.g).
		Where("instance_id = ?", instanceID).Order("position ASC").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.NotebookSection, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

// SaveNotebookSection upserts under notebook_rev CAS inside one
// transaction: verify the revision, write the row, then renumber
// positions when `after` reorders. Returns the row and new revision.
func (d *sqlDB) SaveNotebookSection(ctx context.Context, instanceID string, expectedRev int64, row *store.NotebookSection, after string) (*store.NotebookSection, int64, error) {
	var saved *store.NotebookSection
	var newRev int64
	err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inst, err := gorm.G[instanceRow](tx, clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", instanceID).Take(ctx)
		if err != nil {
			return mapNotFound(err)
		}
		if inst.NotebookRev != expectedRev {
			return store.ErrConflict
		}
		existing, err := gorm.G[notebookSectionRow](tx).
			Where("instance_id = ? AND name = ?", instanceID, row.Name).Take(ctx)
		have := err == nil
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if !have {
			cnt, cerr := gorm.G[notebookSectionRow](tx).
				Where("instance_id = ?", instanceID).Count(ctx, "*")
			if cerr != nil {
				return cerr
			}
			if cnt >= 200 {
				return fmt.Errorf("gormstore: notebook section limit reached")
			}
		}
		now := time.Now().UTC()
		if !have {
			row.Position = -1 // assigned by renumber below
			row.CreatedAt = now
		} else {
			row.Position = existing.Position
			row.CreatedAt = existing.CreatedAt.UTC()
			if row.CodeSHA256 == "" {
				row.CodeSHA256 = existing.CodeSHA256
			}
		}
		row.UpdatedAt = now
		if row.EditedAt.IsZero() {
			row.EditedAt = now
		}
		rr := sectionRowOf(row)
		if have {
			// Edits touch author fields and static analysis only; last-run
			// facts (last_*, succeeded_before, effects) change exclusively
			// through StampSectionRun so an edit reads as stale, not erased.
			defsJ, _ := json.Marshal(rr.Defines)
			usesJ, _ := json.Marshal(rr.Uses)
			depsJ, _ := json.Marshal(rr.DependsOn)
			if _, err := gorm.G[notebookSectionRow](tx).
				Where("instance_id = ? AND name = ?", instanceID, row.Name).
				Set(
					col("position", rr.Position), col("description", rr.Description),
					col("code", rr.Code), col("code_sha256", rr.CodeSHA256),
					col("rerun", rr.Rerun),
					col("defines", string(defsJ)), col("uses", string(usesJ)),
					col("depends_on", string(depsJ)),
					col("updated_by", rr.UpdatedBy), col("edited_at", rr.EditedAt),
					col("updated_at", rr.UpdatedAt),
				).Update(ctx); err != nil {
				return err
			}
		} else {
			if err := gorm.G[notebookSectionRow](tx).Create(ctx, &rr); err != nil {
				return err
			}
		}
		// Reorder when needed: append (new, no after), insert after a
		// named section, or keep the stored position.
		if after != "" || (!have && row.Position < 0) {
			rows, lerr := gorm.G[notebookSectionRow](tx).
				Where("instance_id = ?", instanceID).Order("position ASC").Find(ctx)
			if lerr != nil {
				return lerr
			}
			names := make([]string, 0, len(rows))
			for _, r := range rows {
				names = append(names, r.Name)
			}
			// Remove the saved section, then insert at the right slot.
			filtered := names[:0]
			for _, n := range names {
				if n != row.Name {
					filtered = append(filtered, n)
				}
			}
			names = filtered
			idx := len(names)
			if after != "" {
				found := false
				for i, n := range names {
					if n == after {
						idx = i + 1
						found = true
						break
					}
				}
				if !found {
					return store.ErrNotFound
				}
			}
			names = append(names[:idx], append([]string{row.Name}, names[idx:]...)...)
			for i, n := range names {
				if _, uerr := gorm.G[notebookSectionRow](tx).
					Where("instance_id = ? AND name = ?", instanceID, n).
					Set(col("position", int64(i))).Update(ctx); uerr != nil {
					return uerr
				}
			}
		}
		nrev := inst.NotebookRev + 1
		if _, uerr := gorm.G[instanceRow](tx).
			Where("id = ?", instanceID).
			Set(col("notebook_rev", nrev)).Update(ctx); uerr != nil {
			return uerr
		}
		newRev = nrev
		fresh, ferr := gorm.G[notebookSectionRow](tx).
			Where("instance_id = ? AND name = ?", instanceID, row.Name).Take(ctx)
		if ferr != nil {
			return mapNotFound(ferr)
		}
		saved = fresh.toStore()
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return saved, newRev, nil
}

func (d *sqlDB) DeleteNotebookSection(ctx context.Context, instanceID, name string, revision int64) ([]string, int64, error) {
	var affected []string
	var newRev int64
	err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inst, err := gorm.G[instanceRow](tx, clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", instanceID).Take(ctx)
		if err != nil {
			return mapNotFound(err)
		}
		if inst.NotebookRev != revision {
			return store.ErrConflict
		}
		// Sections whose `uses` name a define this section owned.
		victim, err := gorm.G[notebookSectionRow](tx).
			Where("instance_id = ? AND name = ?", instanceID, name).Take(ctx)
		if err != nil {
			return mapNotFound(err)
		}
		defs := victim.Defines
		if len(defs) > 0 {
			others, lerr := gorm.G[notebookSectionRow](tx).
				Where("instance_id = ? AND name != ?", instanceID, name).Find(ctx)
			if lerr != nil {
				return lerr
			}
			defset := map[string]bool{}
			for _, df := range defs {
				defset[df] = true
			}
			for _, o := range others {
				for _, u := range o.Uses {
					if defset[u] {
						affected = append(affected, o.Name)
						break
					}
				}
			}
		}
		if _, derr := gorm.G[notebookSectionRow](tx).
			Where("instance_id = ? AND name = ?", instanceID, name).Delete(ctx); derr != nil {
			return derr
		}
		// Close the position gap.
		rows, lerr := gorm.G[notebookSectionRow](tx).
			Where("instance_id = ?", instanceID).Order("position ASC").Find(ctx)
		if lerr != nil {
			return lerr
		}
		for i, r := range rows {
			if r.Position != int64(i) {
				if _, uerr := gorm.G[notebookSectionRow](tx).
					Where("instance_id = ? AND name = ?", instanceID, r.Name).
					Set(col("position", int64(i))).Update(ctx); uerr != nil {
					return uerr
				}
			}
		}
		nrev := inst.NotebookRev + 1
		if _, uerr := gorm.G[instanceRow](tx).
			Where("id = ?", instanceID).
			Set(col("notebook_rev", nrev)).Update(ctx); uerr != nil {
			return uerr
		}
		newRev = nrev
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return affected, newRev, nil
}

func (d *sqlDB) StampSectionRun(ctx context.Context, instanceID, name, execID, status string, incarnation, runSeq int64, at time.Time, effects []string, succeeded bool, codeSHA, token string) (int64, error) {
	var newRev int64
	err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inst, err := gorm.G[instanceRow](tx, clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", instanceID).Take(ctx)
		if err != nil {
			return mapNotFound(err)
		}
		// The stamp is only valid while the instance is still running
		// under this op token in this incarnation — a late result must
		// never write run facts onto a settled or restored row.
		if inst.Status != string(types.InstanceRunning) ||
			inst.OpToken != token || inst.Incarnation != incarnation {
			return store.ErrConflict
		}
		sets := []clause.Assigner{
			col("last_exec_id", execID),
			col("last_incarnation", incarnation),
			col("last_run_seq", runSeq),
			col("last_status", status),
			col("last_code_sha256", codeSHA),
			col("last_run_at", at.UTC()),
			col("updated_at", at.UTC()),
		}
		if succeeded {
			sets = append(sets, col("succeeded_before", true))
		}
		if effects != nil {
			ej, _ := json.Marshal(effects)
			sets = append(sets, col("effects", string(ej)))
		}
		if _, uerr := gorm.G[notebookSectionRow](tx).
			Where("instance_id = ? AND name = ?", instanceID, name).
			Set(sets...).Update(ctx); uerr != nil {
			return uerr
		}
		nrev := inst.NotebookRev + 1
		if _, uerr := gorm.G[instanceRow](tx).
			Where("id = ?", instanceID).
			Set(col("notebook_rev", nrev)).Update(ctx); uerr != nil {
			return uerr
		}
		newRev = nrev
		return nil
	})
	if err != nil {
		return 0, err
	}
	return newRev, nil
}

// --- executions ---

func (d *sqlDB) CreateExecution(ctx context.Context, e *store.Execution) error {
	if !e.Status.Valid() || !e.ErrorType.Valid() {
		return fmt.Errorf("gormstore: invalid exec status/error type %q/%q", e.Status, e.ErrorType)
	}
	if e.ID == "" {
		e.ID = store.NewID(store.PrefixExecution)
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	wsID := e.WorkspaceID
	if wsID == "" && e.InstanceID != "" {
		if loc, err := d.LocateTenantResource(ctx, store.ResourceInstance, e.InstanceID); err == nil {
			wsID = loc.WorkspaceID
			e.WorkspaceID = wsID
		}
	}
	return gorm.G[execRow](d.g).Create(ctx, &execRow{
		ID: e.ID, WorkspaceID: wsID, InstanceID: e.InstanceID, UserID: e.UserID,
		CodeSHA256: e.CodeSHA256, CodeSnippet: e.CodeSnippet, Code: e.Code,
		Status: string(e.Status), ErrorType: string(e.ErrorType),
		DurationMs: e.DurationMs, Steps: int64(e.Steps),
		OutputBytes: e.OutputBytes, Via: string(e.Via),
		Output: e.Output, OutputTruncated: e.OutputTruncated,
		ErrorMessage: e.ErrorMessage, ErrorBacktrace: e.ErrorBacktrace,
		Displays: string(e.Displays), DisplayCount: int64(e.DisplayCount),
		CreatedAt:   e.CreatedAt.UTC(),
		SectionName: e.SectionName, Incarnation: e.Incarnation,
	})
}

func (d *sqlDB) GetExecution(ctx context.Context, workspaceID, id string) (*store.Execution, error) {
	if workspaceID == "" {
		return nil, store.ErrNotFound
	}
	row, err := gorm.G[execRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListExecutions(ctx context.Context, workspaceID, instanceID string, limit int) ([]*store.Execution, error) {
	if workspaceID == "" {
		return []*store.Execution{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := gorm.G[execRow](d.g).Where("workspace_id = ? AND instance_id = ?", workspaceID, instanceID).
		Order("created_at DESC").Limit(limit).Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Execution, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

// --- audit ---

const auditInsertBatchSize = 100

func (d *sqlDB) InsertAuditEvents(ctx context.Context, evs []store.AuditEvent) error {
	if len(evs) == 0 {
		return nil
	}
	rows := make([]auditRow, 0, len(evs))
	for _, e := range evs {
		if !e.Decision.Valid() || !e.Phase.Valid() || !e.Capability.Valid() {
			return fmt.Errorf("gormstore: invalid audit decision/phase/capability %q/%q/%q",
				e.Decision, e.Phase, e.Capability)
		}
		if e.ID == "" {
			e.ID = store.NewID(store.PrefixAudit)
		}
		if e.WorkspaceID == "" {
			return fmt.Errorf("gormstore: audit event %s workspace_id required", e.ID)
		}
		rows = append(rows, auditRow{
			ID: e.ID, Ts: e.Ts.UTC(), UserID: e.UserID,
			InstanceID: e.InstanceID, WorkspaceID: e.WorkspaceID, ExecID: e.ExecID,
			Capability: string(e.Capability), Op: string(e.Op),
			Args: e.Args, Phase: string(e.Phase), Decision: string(e.Decision),
			Reason: e.Reason, Error: e.Error, DurationMs: e.DurationMs,
		})
	}
	return d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.CreateInBatches(rows, auditInsertBatchSize).Error
	})
}

// scanTime scans SQLite string/byte timestamps and PostgreSQL time.Time values
// reliably even from subqueries where SQLite omits declared column affinity.
type scanTime struct {
	time.Time
}

func (st scanTime) Value() (driver.Value, error) {
	return st.Time.UTC(), nil
}

func (st *scanTime) Scan(src any) error {
	if src == nil {
		st.Time = time.Time{}
		return nil
	}
	switch v := src.(type) {
	case time.Time:
		st.Time = v.UTC()
		return nil
	case []byte:
		return st.parseString(string(v))
	case string:
		return st.parseString(v)
	default:
		return fmt.Errorf("gormstore: cannot scan %T into time", src)
	}
}

func (st *scanTime) parseString(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		st.Time = time.Time{}
		return nil
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999+00:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			st.Time = t.UTC()
			return nil
		}
	}
	return fmt.Errorf("gormstore: unrecognized timestamp %q", s)
}

func (d *sqlDB) ExecutionActivity(ctx context.Context, ids []string) (map[string]*store.ExecActivity, error) {
	out := map[string]*store.ExecActivity{}
	if len(ids) == 0 {
		return out, nil
	}
	// Compute counts in SQL so the API never loads full execution history into memory.
	var aggRows []struct {
		InstanceID string
		Runs       int
		DeniedRuns int
		FailedRuns int
	}
	err := d.g.WithContext(ctx).Raw(
		`SELECT instance_id,
		        COUNT(*) AS runs,
		        COALESCE(SUM(CASE WHEN status = ? AND error_type = ? THEN 1 ELSE 0 END), 0) AS denied_runs,
		        COALESCE(SUM(CASE WHEN status = ? AND error_type <> ? THEN 1 ELSE 0 END), 0) AS failed_runs
		 FROM executions
		 WHERE instance_id IN ?
		 GROUP BY instance_id`,
		string(types.ExecError), string(types.ErrPolicyDenied),
		string(types.ExecError), string(types.ErrPolicyDenied),
		ids,
	).Scan(&aggRows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range aggRows {
		out[r.InstanceID] = &store.ExecActivity{
			InstanceID: r.InstanceID,
			Runs:       r.Runs,
			DeniedRuns: r.DeniedRuns,
			FailedRuns: r.FailedRuns,
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	// Fetch only the single most recent execution per instance via window function.
	var latestRows []struct {
		InstanceID string
		Status     string
		CreatedAt  scanTime
	}
	err = d.g.WithContext(ctx).Raw(
		`SELECT instance_id, status, created_at
		 FROM (
		     SELECT instance_id, status, created_at,
		            ROW_NUMBER() OVER (PARTITION BY instance_id ORDER BY created_at DESC, id DESC) AS rn
		     FROM executions
		     WHERE instance_id IN ?
		 ) ranked
		 WHERE rn = 1`,
		ids,
	).Scan(&latestRows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range latestRows {
		if a := out[r.InstanceID]; a != nil {
			t := r.CreatedAt.UTC()
			a.LastRunAt = &t
			a.LastStatus = r.Status
		}
	}
	return out, nil
}

func (d *sqlDB) ListAuditEvents(ctx context.Context, f store.AuditFilter) ([]*store.AuditEvent, error) {
	q := gorm.G[auditRow](d.g).Order("ts DESC")
	if f.InstanceID != "" {
		// The instance's access was already checked; the composite index
		// walks (instance_id, ts) directly.
		q = q.Where("instance_id = ?", f.InstanceID)
	} else if f.WorkspaceID != "" {
		q = q.Where("workspace_id = ?", f.WorkspaceID)
	}
	if f.ExecID != "" {
		q = q.Where("exec_id = ?", f.ExecID)
	}
	if f.Before != nil {
		q = q.Where("ts < ?", f.Before.UTC())
	}
	limit := f.Limit
	if limit <= 0 {
		limit = store.DefaultAuditListLimit
	}
	if limit > store.MaxAuditListLimit {
		limit = store.MaxAuditListLimit
	}
	q = q.Limit(limit)
	rows, err := q.Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.AuditEvent, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

// --- policies ---

func (d *sqlDB) createPolicy(ctx context.Context, p *store.Policy) error {
	if err := requireWorkspaceID(p.WorkspaceID); err != nil {
		return err
	}
	if p.ID == "" {
		p.ID = store.NewID(store.PrefixPolicy)
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	err := gorm.G[policyRow](d.g).Create(ctx, &policyRow{
		ID: p.ID, UserID: p.UserID, WorkspaceID: p.WorkspaceID, Name: p.Name, Rego: p.Rego,
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(),
	})
	return mapWriteErr(err)
}

func (d *sqlDB) GetPolicy(ctx context.Context, workspaceID, id string) (*store.Policy, error) {
	if workspaceID == "" {
		return nil, store.ErrNotFound
	}
	row, err := gorm.G[policyRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListPolicies(ctx context.Context, workspaceID string) ([]*store.Policy, error) {
	rows, err := gorm.G[policyRow](d.g).Where("workspace_id = ?", workspaceID).
		Order("created_at").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Policy, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) updatePolicy(ctx context.Context, p *store.Policy) error {
	if p.WorkspaceID == "" {
		return store.ErrNotFound
	}
	p.UpdatedAt = time.Now().UTC()
	n, err := gorm.G[policyRow](d.g).Where("workspace_id = ? AND id = ?", p.WorkspaceID, p.ID).Set(
		col("name", p.Name),
		col("rego", p.Rego),
		col("updated_at", p.UpdatedAt),
	).Update(ctx)
	if err != nil {
		return mapWriteErr(err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) deletePolicy(ctx context.Context, workspaceID, id string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	n, err := gorm.G[policyRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// --- llm providers ---

func (d *sqlDB) createLLMProvider(ctx context.Context, p *store.LLMProvider) error {
	if err := requireWorkspaceID(p.WorkspaceID); err != nil {
		return err
	}
	if p.ID == "" {
		p.ID = store.NewID(store.PrefixLLMProvider)
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	err := gorm.G[llmProviderRow](d.g).Create(ctx, &llmProviderRow{
		ID: p.ID, UserID: p.UserID, WorkspaceID: p.WorkspaceID, Name: p.Name,
		Source: p.Source, Sum: p.Sum, Models: p.Models, Config: string(p.Config),
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(),
	})
	return mapWriteErr(err)
}

func (d *sqlDB) GetLLMProvider(ctx context.Context, workspaceID, id string) (*store.LLMProvider, error) {
	if workspaceID == "" {
		return nil, store.ErrNotFound
	}
	row, err := gorm.G[llmProviderRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListLLMProviders(ctx context.Context, workspaceID string) ([]*store.LLMProvider, error) {
	rows, err := gorm.G[llmProviderRow](d.g).Where("workspace_id = ?", workspaceID).
		Order("created_at").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.LLMProvider, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) updateLLMProvider(ctx context.Context, p *store.LLMProvider) error {
	if p.WorkspaceID == "" {
		return store.ErrNotFound
	}
	p.UpdatedAt = time.Now().UTC()
	mj, err := json.Marshal(p.Models)
	if err != nil {
		return err
	}
	n, err := gorm.G[llmProviderRow](d.g).Where("workspace_id = ? AND id = ?", p.WorkspaceID, p.ID).Set(
		col("name", p.Name),
		col("source", p.Source),
		col("sum", p.Sum),
		col("models", string(mj)),
		col("config", string(p.Config)),
		col("updated_at", p.UpdatedAt),
	).Update(ctx)
	if err != nil {
		return mapWriteErr(err)
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) deleteLLMProvider(ctx context.Context, workspaceID, id string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	n, err := gorm.G[llmProviderRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// --- secrets ---

func (d *sqlDB) createSecret(ctx context.Context, s *store.Secret) error {
	if err := requireWorkspaceID(s.WorkspaceID); err != nil {
		return err
	}
	if s.ID == "" {
		s.ID = store.NewID(store.PrefixSecret)
	}
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	domains := s.AllowedDomains
	if domains == nil {
		domains = []string{}
	}
	err := gorm.G[secretRow](d.g).Create(ctx, &secretRow{
		ID: s.ID, UserID: s.UserID, WorkspaceID: s.WorkspaceID, Name: s.Name, Ciphertext: s.Ciphertext,
		AllowedDomains: domains, CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC(),
	})
	return mapWriteErr(err)
}

func (d *sqlDB) GetSecret(ctx context.Context, workspaceID, id string) (*store.Secret, error) {
	if workspaceID == "" {
		return nil, store.ErrNotFound
	}
	row, err := gorm.G[secretRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) GetSecretByName(ctx context.Context, workspaceID, name string) (*store.Secret, error) {
	row, err := gorm.G[secretRow](d.g).
		Where("workspace_id = ? AND name = ?", workspaceID, name).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListSecrets(ctx context.Context, workspaceID string) ([]*store.Secret, error) {
	rows, err := gorm.G[secretRow](d.g).Where("workspace_id = ?", workspaceID).
		Order("name").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Secret, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) updateSecret(ctx context.Context, s *store.Secret) error {
	if s.WorkspaceID == "" {
		return store.ErrNotFound
	}
	s.UpdatedAt = time.Now().UTC()
	domains := s.AllowedDomains
	if domains == nil {
		domains = []string{}
	}
	dj, err := json.Marshal(domains)
	if err != nil {
		return err
	}
	n, err := gorm.G[secretRow](d.g).Where("workspace_id = ? AND id = ?", s.WorkspaceID, s.ID).Set(
		col("ciphertext", s.Ciphertext),
		col("allowed_domains", string(dj)),
		col("updated_at", s.UpdatedAt),
	).Update(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) deleteSecret(ctx context.Context, workspaceID, id string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	n, err := gorm.G[secretRow](d.g).Where("workspace_id = ? AND id = ?", workspaceID, id).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// --- workspaces ---

func (d *sqlDB) CreateWorkspace(ctx context.Context, w *store.Workspace) error {
	if w.ID == "" {
		w.ID = store.NewID(store.PrefixWorkspace)
	}
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now().UTC()
	}
	return mapWriteErr(gorm.G[workspaceRow](d.g).Create(ctx, &workspaceRow{
		ID: w.ID, Name: w.Name, Personal: w.Personal, CreatedAt: w.CreatedAt.UTC(),
	}))
}

func (d *sqlDB) GetWorkspace(ctx context.Context, id string) (*store.Workspace, error) {
	w, err := gorm.G[workspaceRow](d.g).Where("id = ?", id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return w.toStore(), nil
}

func (d *sqlDB) AddMember(ctx context.Context, m *store.Member) error {
	return mapWriteErr(gorm.G[memberRow](d.g).Create(ctx, &memberRow{
		WorkspaceID: m.WorkspaceID, UserID: m.UserID, Role: string(m.Role),
	}))
}

func (d *sqlDB) GetMember(ctx context.Context, workspaceID, userID string) (*store.Member, error) {
	row, err := gorm.G[memberRow](d.g).
		Where("workspace_id = ? AND user_id = ?", workspaceID, userID).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return &store.Member{WorkspaceID: row.WorkspaceID, UserID: row.UserID, Role: types.Role(row.Role)}, nil
}

func (d *sqlDB) ListMemberships(ctx context.Context, userID string) ([]*store.Membership, error) {
	rows, err := gorm.G[memberRow](d.g).Where("user_id = ?", userID).Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Membership, 0, len(rows))
	for _, r := range rows {
		w, err := gorm.G[workspaceRow](d.g).Where("id = ?", r.WorkspaceID).Take(ctx)
		if err != nil {
			return nil, mapNotFound(err)
		}
		out = append(out, &store.Membership{
			Workspace: w.toStore(),
			Role:      types.Role(r.Role),
		})
	}
	return out, nil
}

// createPersonalWorkspace writes the personal workspace + owner
// membership inside an existing transaction.
func createPersonalWorkspace(ctx context.Context, tx *gorm.DB, u *store.User, now time.Time) error {
	ws := workspaceRow{ID: store.PersonalWorkspaceID(u.ID), Personal: true, CreatedAt: now}
	ws.Name = u.Name
	if ws.Name == "" {
		ws.Name = u.Email
	}
	if err := gorm.G[workspaceRow](tx).Create(ctx, &ws); err != nil {
		return mapWriteErr(err)
	}
	return mapWriteErr(gorm.G[memberRow](tx).Create(ctx, &memberRow{
		WorkspaceID: ws.ID, UserID: u.ID, Role: string(store.RoleOwner),
	}))
}

// --- shares ---

func (d *sqlDB) CreateShare(ctx context.Context, sh *store.Share) error {
	if sh.CreatedAt.IsZero() {
		sh.CreatedAt = time.Now().UTC()
	}
	wsID := sh.WorkspaceID
	if wsID == "" && sh.InstanceID != "" {
		if loc, err := d.LocateTenantResource(ctx, store.ResourceInstance, sh.InstanceID); err == nil {
			wsID = loc.WorkspaceID
			sh.WorkspaceID = wsID
		}
	}
	// Upsert: the share role can be updated by re-adding.
	err := gorm.G[shareRow](d.g, clause.OnConflict{
		Columns:   []clause.Column{{Name: "instance_id"}, {Name: "user_id"}},
		DoUpdates: clause.Set{col("role", sh.Role), col("workspace_id", wsID)},
	}).Create(ctx, &shareRow{
		WorkspaceID: wsID, InstanceID: sh.InstanceID, UserID: sh.UserID, Role: string(sh.Role),
		CreatedBy: sh.CreatedBy, CreatedAt: sh.CreatedAt.UTC(),
	})
	return mapWriteErr(err)
}

func (d *sqlDB) DeleteShare(ctx context.Context, workspaceID, instanceID, userID string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	n, err := gorm.G[shareRow](d.g).
		Where("workspace_id = ? AND instance_id = ? AND user_id = ?", workspaceID, instanceID, userID).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) GetShare(ctx context.Context, workspaceID, instanceID, userID string) (*store.Share, error) {
	if workspaceID == "" {
		return nil, store.ErrNotFound
	}
	row, err := gorm.G[shareRow](d.g).
		Where("workspace_id = ? AND instance_id = ? AND user_id = ?", workspaceID, instanceID, userID).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return &store.Share{WorkspaceID: row.WorkspaceID, InstanceID: row.InstanceID, UserID: row.UserID,
		Role: types.Role(row.Role), CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt.UTC()}, nil
}

func (d *sqlDB) ListShares(ctx context.Context, workspaceID, instanceID string) ([]*store.ShareInfo, error) {
	if workspaceID == "" {
		return []*store.ShareInfo{}, nil
	}
	var rows []struct {
		WorkspaceID string
		InstanceID  string
		UserID      string
		Role        string
		CreatedBy   string
		CreatedAt   time.Time
		Email       string
		Name        string
	}
	err := d.g.WithContext(ctx).Table("shares").
		Select("shares.*, users.email AS email, users.name AS name").
		Joins("LEFT JOIN users ON users.id = shares.user_id").
		Where("shares.workspace_id = ? AND shares.instance_id = ?", workspaceID, instanceID).
		Order("shares.created_at").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]*store.ShareInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, &store.ShareInfo{
			Share: store.Share{WorkspaceID: r.WorkspaceID, InstanceID: r.InstanceID, UserID: r.UserID,
				Role: types.Role(r.Role), CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.UTC()},
			Email: r.Email, Name: r.Name,
		})
	}
	return out, nil
}

func (d *sqlDB) ListSharedInstances(ctx context.Context, userID string) ([]*store.Share, error) {
	rows, err := gorm.G[shareRow](d.g).Where("user_id = ?", userID).Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Share, 0, len(rows))
	for _, r := range rows {
		out = append(out, &store.Share{WorkspaceID: r.WorkspaceID, InstanceID: r.InstanceID, UserID: r.UserID,
			Role: types.Role(r.Role), CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.UTC()})
	}
	return out, nil
}

// --- workspace changes ---

func (d *sqlDB) InsertChange(ctx context.Context, c *store.WorkspaceChange) error {
	if c.ID == "" {
		c.ID = store.NewID("chg_")
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	return mapWriteErr(gorm.G[changeRow](d.g).Create(ctx, &changeRow{
		ID: c.ID, WorkspaceID: c.WorkspaceID, ByUserID: c.ByUserID, Change: string(c.Change),
		UserID: c.UserID, InstanceID: c.InstanceID, Role: string(c.Role), CreatedAt: c.CreatedAt.UTC(),
	}))
}

func (d *sqlDB) ListChanges(ctx context.Context, workspaceID string, limit int) ([]*store.WorkspaceChange, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := gorm.G[changeRow](d.g).Where("workspace_id = ?", workspaceID).
		Order("created_at DESC").Limit(limit).Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.WorkspaceChange, 0, len(rows))
	for _, r := range rows {
		out = append(out, &store.WorkspaceChange{
			ID: r.ID, WorkspaceID: r.WorkspaceID, ByUserID: r.ByUserID, Change: types.ChangeKind(r.Change),
			UserID: r.UserID, InstanceID: r.InstanceID, Role: types.Role(r.Role), CreatedAt: r.CreatedAt.UTC(),
		})
	}
	return out, nil
}

// --- member / workspace management ---

func (d *sqlDB) UpdateWorkspace(ctx context.Context, w *store.Workspace) error {
	n, err := gorm.G[workspaceRow](d.g).Where("id = ?", w.ID).Set(
		col("name", w.Name),
	).Update(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) LockWorkspace(ctx context.Context, id string) error {
	// SQLite ignores FOR UPDATE. Acquire its writer lock before a caller
	// reads quota state, so concurrent admissions cannot both pass the read.
	if d.g.Dialector.Name() == "sqlite" {
		if err := d.g.WithContext(ctx).Exec("UPDATE workspaces SET id = id WHERE id = ?", id).Error; err != nil {
			return err
		}
	}
	_, err := gorm.G[workspaceRow](d.g, clause.Locking{Strength: "UPDATE"}).
		Where("id = ?", id).Take(ctx)
	return mapNotFound(err)
}

func (d *sqlDB) DeleteWorkspace(ctx context.Context, id string) error {
	n, err := gorm.G[workspaceRow](d.g).Where("id = ?", id).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) ListMembers(ctx context.Context, workspaceID string) ([]*store.MemberInfo, error) {
	var rows []struct {
		UserID string
		Email  string
		Name   string
		Role   string
	}
	err := d.g.WithContext(ctx).Table("members").
		Select("members.user_id, users.email AS email, users.name AS name, members.role").
		Joins("LEFT JOIN users ON users.id = members.user_id").
		Where("members.workspace_id = ?", workspaceID).
		Order("members.user_id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]*store.MemberInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, &store.MemberInfo{UserID: r.UserID, Email: r.Email, Name: r.Name, Role: types.Role(r.Role)})
	}
	return out, nil
}

func (d *sqlDB) UpdateMember(ctx context.Context, m *store.Member) error {
	n, err := gorm.G[memberRow](d.g).
		Where("workspace_id = ? AND user_id = ?", m.WorkspaceID, m.UserID).Set(
		col("role", m.Role),
	).Update(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) DeleteMember(ctx context.Context, workspaceID, userID string) error {
	n, err := gorm.G[memberRow](d.g).
		Where("workspace_id = ? AND user_id = ?", workspaceID, userID).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) CountMembers(ctx context.Context, workspaceID string, role types.Role) (int, error) {
	n, err := gorm.G[memberRow](d.g).
		Where("workspace_id = ? AND role = ?", workspaceID, string(role)).Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) RevokeBoundKeys(ctx context.Context, boundID string) error {
	now := time.Now().UTC()
	_, err := gorm.G[keyRow](d.g).Where("bound_id = ? AND revoked_at IS NULL", boundID).
		Update(ctx, "revoked_at", now)
	return err
}

func (d *sqlDB) RevokeUserKeys(ctx context.Context, workspaceID, userID string) error {
	now := time.Now().UTC()
	_, err := gorm.G[keyRow](d.g).
		Where("workspace_id = ? AND user_id = ? AND revoked_at IS NULL", workspaceID, userID).
		Set(col("revoked_at", now)).Update(ctx)
	return err
}

func (d *sqlDB) GetUserByEmail(ctx context.Context, email string) (*store.User, error) {
	row, err := gorm.G[userRow](d.g).Where("email = ?", email).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) Tx(ctx context.Context, fn func(store.Store) error) error {
	return d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&sqlDB{g: tx})
	})
}

// workspaceWrite runs fn inside a transaction that holds the workspace
// lock — the serialization point for every workspace-scoped mutation
// (policies, secrets, providers, module drafts, application drafts).
// Reads inside fn see the locked snapshot.
func (d *sqlDB) workspaceWrite(ctx context.Context, workspaceID string, fn func(tx *sqlDB) error) error {
	return d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		bound := &sqlDB{g: tx}
		if err := bound.LockWorkspace(ctx, workspaceID); err != nil {
			return err
		}
		return fn(bound)
	})
}

// --- workspace-locked mutation entry points ---
// All workspace-scoped mutations funnel through workspaceWrite so a
// reviewed publish's dependency snapshot cannot interleave with
// concurrent policy/secret/provider/module/application writes.

func (d *sqlDB) CreatePolicy(ctx context.Context, p *store.Policy) error {
	return d.workspaceWrite(ctx, p.WorkspaceID, func(tx *sqlDB) error { return tx.createPolicy(ctx, p) })
}

func (d *sqlDB) UpdatePolicy(ctx context.Context, p *store.Policy) error {
	if p.WorkspaceID == "" {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, p.WorkspaceID, func(tx *sqlDB) error {
		return tx.updatePolicy(ctx, p)
	})
}

func (d *sqlDB) DeletePolicy(ctx context.Context, workspaceID, id string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, workspaceID, func(tx *sqlDB) error { return tx.deletePolicy(ctx, workspaceID, id) })
}

func (d *sqlDB) CreateLLMProvider(ctx context.Context, p *store.LLMProvider) error {
	return d.workspaceWrite(ctx, p.WorkspaceID, func(tx *sqlDB) error { return tx.createLLMProvider(ctx, p) })
}

func (d *sqlDB) UpdateLLMProvider(ctx context.Context, p *store.LLMProvider) error {
	if p.WorkspaceID == "" {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, p.WorkspaceID, func(tx *sqlDB) error {
		return tx.updateLLMProvider(ctx, p)
	})
}

func (d *sqlDB) DeleteLLMProvider(ctx context.Context, workspaceID, id string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, workspaceID, func(tx *sqlDB) error { return tx.deleteLLMProvider(ctx, workspaceID, id) })
}

func (d *sqlDB) CreateSecret(ctx context.Context, s *store.Secret) error {
	return d.workspaceWrite(ctx, s.WorkspaceID, func(tx *sqlDB) error { return tx.createSecret(ctx, s) })
}

func (d *sqlDB) UpdateSecret(ctx context.Context, s *store.Secret) error {
	if s.WorkspaceID == "" {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, s.WorkspaceID, func(tx *sqlDB) error {
		return tx.updateSecret(ctx, s)
	})
}

func (d *sqlDB) DeleteSecret(ctx context.Context, workspaceID, id string) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, workspaceID, func(tx *sqlDB) error { return tx.deleteSecret(ctx, workspaceID, id) })
}
