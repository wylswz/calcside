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

// Resource type constants across all 11 domains.
const (
	ResourceWorkspace   = "workspace"
	ResourceInstance    = "instance"
	ResourceApplication = "application"
	ResourceEnvironment = "environment"
	ResourceConnection  = "connection"
	ResourceSecret      = "secret"
	ResourceLLMProvider = "llm_provider"
	ResourcePolicy      = "policy"
	ResourceModule      = "module"
)

// Subject type constants.
const (
	SubjectUser = "user"
)

// Permission constants covering all 11 domains (both workspace-level
// creation/governance and resource-level operations).
type Permission string

const (
	// Common / aggregate permissions
	PermView      Permission = "view"
	PermRun       Permission = "run"
	PermEdit      Permission = "edit"
	PermUse       Permission = "use"
	PermConfigure Permission = "configure"
	PermManage    Permission = "manage"
	PermDelete    Permission = "delete"

	// 1. Workspace & Governance
	PermManageSettings Permission = "manage_settings"
	PermManageMembers  Permission = "manage_members"
	PermManageGrants   Permission = "manage_grants"
	PermViewAudit      Permission = "view_audit"

	// 2. Notebooks / Instances
	PermCreateInstance Permission = "create_instance"
	PermWriteFiles     Permission = "write_files"
	PermShare          Permission = "share"

	// 3. Applications
	PermCreateApplication Permission = "create_application"
	PermInvoke            Permission = "invoke"
	PermPublish           Permission = "publish"
	PermDeploy            Permission = "deploy"
	PermManageTriggers    Permission = "manage_triggers"

	// 4. Environments
	PermManageEnvironments Permission = "manage_environments"

	// 5. Compute & Quota
	PermViewCompute        Permission = "view_compute"
	PermManageComputeQuota Permission = "manage_compute_quota"

	// 6. Secrets
	PermViewSecrets   Permission = "view_secrets"
	PermManageSecrets Permission = "manage_secrets"

	// 7. Extensions & Connections
	PermManageExtensions  Permission = "manage_extensions"
	PermManageConnections Permission = "manage_connections"

	// 8. LLM Providers
	PermViewLLMProviders   Permission = "view_llm_providers"
	PermManageLLMProviders Permission = "manage_llm_providers"

	// 9. Policies
	PermViewPolicies   Permission = "view_policies"
	PermManagePolicies Permission = "manage_policies"

	// 10. Modules
	PermViewModules   Permission = "view_modules"
	PermManageModules Permission = "manage_modules"

	// 11. API Keys & Interrupts
	PermManageAPIKeys    Permission = "manage_api_keys"
	PermResolveInterrupt Permission = "resolve_interrupt"
)

// PermissionDescriptor documents one workspace-level permission point
// for self-inspection ("My permissions") and admin permission management.
type PermissionDescriptor struct {
	Permission  Permission `json:"permission"`
	Domain      string     `json:"domain"`
	Label       string     `json:"label"`
	Description string     `json:"description"`
	GrantRel    string     `json:"grant_relation,omitempty"`
}

// WorkspacePermissionCatalog lists every fine-grained workspace-level
// permission point in display order.
var WorkspacePermissionCatalog = []PermissionDescriptor{
	{Permission: PermManageGrants, Domain: "Workspace & IAM", Label: "Manage user permissions", Description: "Grant or revoke fine-grained permissions and simulate access for workspace users.", GrantRel: "iam_admin"},
	{Permission: PermManageMembers, Domain: "Workspace & IAM", Label: "Manage workspace members", Description: "Invite, update roles, or remove members in the workspace.", GrantRel: "iam_admin"},
	{Permission: PermManageSettings, Domain: "Workspace & IAM", Label: "Manage workspace settings", Description: "Rename or delete the workspace.", GrantRel: ""},
	{Permission: PermViewAudit, Domain: "Workspace & IAM", Label: "View audit logs", Description: "Inspect execution and capability audit trails.", GrantRel: "auditor"},
	{Permission: PermCreateInstance, Domain: "Notebooks & Instances", Label: "Create notebooks / instances", Description: "Spin up new interactive notebook instances.", GrantRel: "notebook_creator"},
	{Permission: PermCreateApplication, Domain: "Applications", Label: "Create applications", Description: "Author new applications in the workspace.", GrantRel: "app_creator"},
	{Permission: PermPublish, Domain: "Applications", Label: "Publish & release applications", Description: "Publish, roll back, and deploy application releases.", GrantRel: "release_manager"},
	{Permission: PermManageEnvironments, Domain: "Environments", Label: "Manage environments", Description: "Create, edit, or delete Dev/Debug/Deploy environments and env vars.", GrantRel: "env_admin"},
	{Permission: PermViewCompute, Domain: "Compute & Quota", Label: "View compute & engine profiles", Description: "Inspect engine sizes (XS–XL) and workspace quota utilization.", GrantRel: ""},
	{Permission: PermManageComputeQuota, Domain: "Compute & Quota", Label: "Manage compute quota", Description: "Adjust workspace engine-unit, deployment, and instance ceilings.", GrantRel: "compute_admin"},
	{Permission: PermViewSecrets, Domain: "Secrets", Label: "View secrets metadata", Description: "List secret names and allowed domains (never plaintext).", GrantRel: "sec_admin"},
	{Permission: PermManageSecrets, Domain: "Secrets", Label: "Manage secrets", Description: "Create, rotate, or delete workspace secrets.", GrantRel: "sec_admin"},
	{Permission: PermManageExtensions, Domain: "Extensions & Connections", Label: "Manage extensions", Description: "Manage workspace extension catalog admissions and versions.", GrantRel: "ext_admin"},
	{Permission: PermManageConnections, Domain: "Extensions & Connections", Label: "Manage extension connections", Description: "Create, edit, OAuth-authorize, or delete per-extension connections.", GrantRel: "ext_admin"},
	{Permission: PermManageLLMProviders, Domain: "LLM Providers", Label: "Manage LLM providers", Description: "Configure model providers, API keys, and model lists.", GrantRel: "llm_admin"},
	{Permission: PermManagePolicies, Domain: "Policies & Modules", Label: "Manage Rego policies", Description: "Author or update workspace Rego compliance policies.", GrantRel: "policy_admin"},
	{Permission: PermManageModules, Domain: "Policies & Modules", Label: "Manage shared modules", Description: "Create, edit, publish, or delete shared Starlark modules.", GrantRel: "module_admin"},
	{Permission: PermManageAPIKeys, Domain: "API Keys & Approvals", Label: "Manage API keys", Description: "Create or revoke workspace and bound API keys.", GrantRel: "iam_admin"},
	{Permission: PermResolveInterrupt, Domain: "API Keys & Approvals", Label: "Approve / resolve interrupts", Description: "Approve or resume human-in-the-loop application interrupts.", GrantRel: "approver"},
}

// ValidResourceType reports whether t is a supported fine-grained resource type.
func ValidResourceType(t string) bool {
	switch t {
	case ResourceWorkspace, ResourceInstance, ResourceApplication,
		ResourceEnvironment, ResourceConnection, ResourceSecret,
		ResourceLLMProvider, ResourcePolicy, ResourceModule:
		return true
	default:
		return false
	}
}

// ValidRelationForResource checks that rel is a valid fine-grained
// grant relation for resourceType (preventing invalid SpiceDB tuples).
func ValidRelationForResource(resourceType, rel string) bool {
	switch resourceType {
	case ResourceWorkspace:
		switch rel {
		case "iam_admin", "env_admin", "compute_admin", "sec_admin",
			"ext_admin", "llm_admin", "policy_admin", "module_admin",
			"app_creator", "notebook_creator", "release_manager",
			"auditor", "approver":
			return true
		}
		return false
	case ResourceApplication:
		switch rel {
		case "app_viewer", "app_invoker", "app_developer", "app_releaser", "app_editor", "app_admin":
			return true
		}
		return false
	case ResourceEnvironment:
		return rel == "env_viewer" || rel == "env_deployer" || rel == "env_admin"
	case ResourceConnection:
		return rel == "conn_viewer" || rel == "conn_user" || rel == "conn_editor" || rel == "conn_admin"
	case ResourceInstance:
		return rel == "share_viewer" || rel == "share_editor"
	case ResourceSecret:
		return rel == "secret_viewer" || rel == "secret_user" || rel == "secret_admin"
	case ResourceLLMProvider:
		return rel == "llm_admin"
	case ResourcePolicy:
		return rel == "policy_admin"
	case ResourceModule:
		return rel == "module_editor" || rel == "module_publisher"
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
