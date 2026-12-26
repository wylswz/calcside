// Package authz defines the backend-agnostic fine-grained authorization
// abstraction (Subject × Permission × Resource) and ships two
// implementations: an embedded store-backed ReBAC engine (LocalEngine)
// and a SpiceDB HTTP API v1 engine (SpiceDBEngine).
package authz

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"strings"
	"time"

	common "calcside/internal/config"
)

//go:embed schema.zed
var SchemaZed string

// Resource type constants.
const (
	ResourceWorkspace   = "workspace"
	ResourceInstance    = "instance"
	ResourceApplication = "application"
	ResourceEnvironment = "environment"
	ResourceConnection  = "connection"
	ResourceSecret      = "secret"
	ResourcePolicy      = "policy"
)

// Subject type constants.
const (
	SubjectUser = "user"
)

// Permission constants.
type Permission string

const (
	PermView           Permission = "view"
	PermRun            Permission = "run"
	PermInvoke         Permission = "invoke"
	PermConfigure      Permission = "configure"
	PermDeploy         Permission = "deploy"
	PermManage         Permission = "manage"
	PermDelete         Permission = "delete"
	PermManageTriggers Permission = "manage_triggers"
)

// ValidResourceType reports whether t is a supported fine-grained resource type.
func ValidResourceType(t string) bool {
	switch t {
	case ResourceWorkspace, ResourceInstance, ResourceApplication,
		ResourceEnvironment, ResourceConnection, ResourceSecret, ResourcePolicy:
		return true
	default:
		return false
	}
}

// ValidRelationForResource checks that rel is a valid fine-grained
// grant relation for resourceType (preventing invalid SpiceDB tuples).
func ValidRelationForResource(resourceType, rel string) bool {
	switch resourceType {
	case ResourceApplication:
		return rel == "app_viewer" || rel == "app_invoker" || rel == "app_editor"
	case ResourceEnvironment:
		return rel == "env_viewer" || rel == "env_deployer"
	case ResourceConnection:
		return rel == "conn_viewer" || rel == "conn_editor"
	case ResourceInstance:
		return rel == "share_viewer" || rel == "share_editor"
	case ResourceSecret:
		return rel == "secret_viewer"
	default:
		return false
	}
}

// Subject identifies who is requesting access.
type Subject struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// UserSubject returns a Subject for a Calcside user ID.
func UserSubject(userID string) Subject {
	return Subject{Type: SubjectUser, ID: userID}
}

// Resource identifies the target object being accessed.
type Resource struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// CheckRequest asks whether Subject has Permission on Resource.
type CheckRequest struct {
	Subject    Subject    `json:"subject"`
	Permission Permission `json:"permission"`
	Resource   Resource   `json:"resource"`
}

// Relationship represents a single Zanzibar tuple:
// (Resource#Relation@Subject).
type Relationship struct {
	Resource Resource `json:"resource"`
	Relation string   `json:"relation"`
	Subject  Subject  `json:"subject"`
}

// UpdateOp specifies whether a relationship tuple is created/touched or deleted.
type UpdateOp string

const (
	OpTouch  UpdateOp = "OPERATION_TOUCH"
	OpDelete UpdateOp = "OPERATION_DELETE"
)

// RelationshipUpdate pairs an operation with a Relationship tuple.
type RelationshipUpdate struct {
	Op           UpdateOp
	Relationship Relationship
}

// Engine is the pluggable fine-grained authorization contract.
// Implementations MUST fail closed (return false, err) on backend failure.
type Engine interface {
	Name() string
	Check(ctx context.Context, req CheckRequest) (bool, error)
	BatchCheck(ctx context.Context, reqs []CheckRequest) ([]bool, error)
	WriteRelationships(ctx context.Context, updates []RelationshipUpdate) error
	LookupResources(ctx context.Context, subject Subject, perm Permission, resourceType string) ([]string, error)
	Health(ctx context.Context) error
	Close() error
}

// Config controls which authorization backend is active.
type Config struct {
	Engine          string // "local" (default) | "spicedb"
	SpiceDBEndpoint string // e.g. "http://localhost:8443"
	SpiceDBToken    string // preshared key
	SpiceDBTimeout  time.Duration
	BootstrapSchema bool
}

// RegisterFlags binds --authz-* flags with CALCSIDE_AUTHZ_* env defaults.
func RegisterFlags(fs *flag.FlagSet, c *Config) {
	fs.StringVar(&c.Engine, "authz-engine", common.EnvOr("AUTHZ_ENGINE", "local"), "authorization engine: local (embedded ReBAC) or spicedb")
	fs.StringVar(&c.SpiceDBEndpoint, "authz-spicedb-endpoint", common.EnvOr("AUTHZ_SPICEDB_ENDPOINT", ""), "SpiceDB HTTP API v1 base URL (e.g. http://localhost:8443)")
	fs.StringVar(&c.SpiceDBToken, "authz-spicedb-token", common.EnvOr("AUTHZ_SPICEDB_TOKEN", ""), "SpiceDB preshared bearer token (never logged)")
	fs.DurationVar(&c.SpiceDBTimeout, "authz-spicedb-timeout", common.EnvDur("AUTHZ_SPICEDB_TIMEOUT", 3*time.Second), "SpiceDB HTTP request timeout")
	fs.BoolVar(&c.BootstrapSchema, "authz-spicedb-bootstrap-schema", common.EnvBool("AUTHZ_SPICEDB_BOOTSTRAP_SCHEMA", true), "write Calcside Zanzibar schema to SpiceDB on startup")
}

// Normalize validates Config.
func (c *Config) Normalize() error {
	c.Engine = strings.ToLower(strings.TrimSpace(c.Engine))
	if c.Engine == "" {
		c.Engine = "local"
	}
	if c.SpiceDBTimeout <= 0 {
		c.SpiceDBTimeout = 3 * time.Second
	}
	switch c.Engine {
	case "local":
		return nil
	case "spicedb":
		c.SpiceDBEndpoint = strings.TrimRight(strings.TrimSpace(c.SpiceDBEndpoint), "/")
		if c.SpiceDBEndpoint == "" {
			return fmt.Errorf("--authz-spicedb-endpoint is required when --authz-engine=spicedb")
		}
		if strings.TrimSpace(c.SpiceDBToken) == "" {
			return fmt.Errorf("--authz-spicedb-token is required when --authz-engine=spicedb")
		}
		return nil
	default:
		return fmt.Errorf("--authz-engine must be 'local' or 'spicedb', got %q", c.Engine)
	}
}
