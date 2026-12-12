// Package cloud defines tenant-scoped resource abstractions (runtime object
// storage, envelope key management, and secret sources) plus the TenantScope
// and typed reference primitives that enforce workspace boundaries by
// construction below the service layer.
package cloud

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// ErrInvalidScope indicates an empty or malformed TenantScope.
	ErrInvalidScope = errors.New("cloud: invalid tenant scope")
	// ErrInvalidRef indicates an empty, zero-value, or malformed resource ref.
	ErrInvalidRef = errors.New("cloud: invalid resource reference")
	// ErrCrossTenant indicates a reference or ciphertext does not belong to the
	// supplied TenantScope. Callers MUST map this to a non-enumerating product
	// error (e.g. not_found) at client-facing boundaries.
	ErrCrossTenant = errors.New("cloud: cross-tenant reference mismatch")
	// ErrNotFound indicates a missing object or secret.
	ErrNotFound = errors.New("cloud: resource not found")
	// ErrExpired indicates a runtime object has passed its TTL.
	ErrExpired = errors.New("cloud: object expired")
	// ErrTooLarge indicates a payload exceeds configured byte limits.
	ErrTooLarge = errors.New("cloud: payload too large")
	// ErrProvider indicates an internal provider error with raw backend details
	// stripped so bucket names, credentials, and provider bodies never leak.
	ErrProvider = errors.New("cloud: provider operation failed")
)

var (
	workspaceIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)
	objectIDRe    = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)
	secretIDRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	opSecretRe    = regexp.MustCompile(`^[a-z][a-z0-9_.-]{1,63}$`)
	resourceIDRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)
)

// TenantScope is an immutable, server-authorized workspace scope constructed
// only after authentication and/or access checks have established the active
// or owning workspace. Its zero value is always invalid.
type TenantScope struct {
	workspaceID string
}

// NewTenantScope validates workspaceID and returns an immutable TenantScope.
func NewTenantScope(workspaceID string) (TenantScope, error) {
	if !workspaceIDRe.MatchString(workspaceID) {
		return TenantScope{}, fmt.Errorf("%w: malformed workspace id", ErrInvalidScope)
	}
	return TenantScope{workspaceID: workspaceID}, nil
}

// Valid reports whether s holds a validated non-empty workspace scope.
func (s TenantScope) Valid() bool {
	return s.workspaceID != "" && workspaceIDRe.MatchString(s.workspaceID)
}

// Validate returns ErrInvalidScope if s is zero-value or malformed.
func (s TenantScope) Validate() error {
	if !s.Valid() {
		return ErrInvalidScope
	}
	return nil
}

// WorkspaceID returns the validated owning workspace identifier.
func (s TenantScope) WorkspaceID() string { return s.workspaceID }

// Equal reports whether s and other represent the same valid workspace scope.
func (s TenantScope) Equal(other TenantScope) bool {
	if !s.Valid() || !other.Valid() {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(s.workspaceID), []byte(other.workspaceID)) == 1
}

// Namespace returns the deterministic, non-reversible tenant namespace token
// embedded in physical object paths (128-bit hex digest).
func (s TenantScope) Namespace() string {
	if !s.Valid() {
		return ""
	}
	sum := sha256.Sum256([]byte("calcside/tenant-ns/v1\x00" + s.workspaceID))
	return hex.EncodeToString(sum[:16])
}

// ObjectKind classifies runtime objects stored in ObjectStore.
type ObjectKind string

const (
	ObjectKindPreview  ObjectKind = "preview"
	ObjectKindExport   ObjectKind = "export"
	ObjectKindArtifact ObjectKind = "artifact"
)

// Valid reports whether k is a supported runtime object kind.
func (k ObjectKind) Valid() bool {
	switch k {
	case ObjectKindPreview, ObjectKindExport, ObjectKindArtifact:
		return true
	default:
		return false
	}
}

// ObjectRef is an opaque, tenant-bound reference returned by ObjectStore.Put.
// Callers cannot construct an arbitrary raw object key; every reference binds
// the tenant namespace derived from TenantScope.
type ObjectRef struct {
	namespace string
	kind      ObjectKind
	objectID  string
	key       string
}

// NewObjectRef constructs a validated tenant-namespaced ObjectRef from a
// server-generated random objectID.
func NewObjectRef(scope TenantScope, kind ObjectKind, objectID string) (ObjectRef, error) {
	if err := scope.Validate(); err != nil {
		return ObjectRef{}, err
	}
	if !kind.Valid() {
		return ObjectRef{}, fmt.Errorf("%w: unsupported object kind %q", ErrInvalidRef, kind)
	}
	if !objectIDRe.MatchString(objectID) {
		return ObjectRef{}, fmt.Errorf("%w: malformed object id", ErrInvalidRef)
	}
	ns := scope.Namespace()
	return ObjectRef{
		namespace: ns,
		kind:      kind,
		objectID:  objectID,
		key:       "tenant/" + ns + "/" + string(kind) + "/" + objectID,
	}, nil
}

// ParseObjectRef parses a serialized physical key (`tenant/<ns>/<kind>/<id>`)
// and verifies it belongs to scope before returning a usable ObjectRef.
func ParseObjectRef(scope TenantScope, rawKey string) (ObjectRef, error) {
	if err := scope.Validate(); err != nil {
		return ObjectRef{}, err
	}
	parts := strings.Split(rawKey, "/")
	if len(parts) != 4 || parts[0] != "tenant" {
		return ObjectRef{}, fmt.Errorf("%w: malformed object key", ErrInvalidRef)
	}
	ns, kind, objID := parts[1], ObjectKind(parts[2]), parts[3]
	if len(ns) != 32 || !isLowerHex(ns) || !kind.Valid() || !objectIDRe.MatchString(objID) {
		return ObjectRef{}, fmt.Errorf("%w: malformed object key components", ErrInvalidRef)
	}
	ref := ObjectRef{
		namespace: ns,
		kind:      kind,
		objectID:  objID,
		key:       rawKey,
	}
	if err := ref.ValidateFor(scope); err != nil {
		return ObjectRef{}, err
	}
	return ref, nil
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// Valid reports whether r is a well-formed non-zero ObjectRef.
func (r ObjectRef) Valid() bool {
	return r.namespace != "" && r.kind.Valid() && r.objectID != "" &&
		r.key == "tenant/"+r.namespace+"/"+string(r.kind)+"/"+r.objectID
}

// ValidateFor verifies that scope is valid, r is non-zero, and r's tenant
// namespace matches scope.Namespace().
func (r ObjectRef) ValidateFor(scope TenantScope) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if !r.Valid() {
		return ErrInvalidRef
	}
	want := scope.Namespace()
	if subtle.ConstantTimeCompare([]byte(r.namespace), []byte(want)) != 1 {
		return ErrCrossTenant
	}
	return nil
}

// Key returns the full tenant-namespaced physical object key.
func (r ObjectRef) Key() string { return r.key }

// Kind returns the runtime object kind.
func (r ObjectRef) Kind() ObjectKind { return r.kind }

// ObjectID returns the server-generated random object identifier.
func (r ObjectRef) ObjectID() string { return r.objectID }

// TenantSecretRef identifies a tenant-owned logical secret bound to one
// workspace scope. It is distinct from OperatorSecretRef so tenant code paths
// can never name operator deployment secrets.
type TenantSecretRef struct {
	workspaceID string
	secretID    string
	name        string
}

// NewTenantSecretRef constructs a workspace-bound TenantSecretRef.
func NewTenantSecretRef(scope TenantScope, secretID, name string) (TenantSecretRef, error) {
	if err := scope.Validate(); err != nil {
		return TenantSecretRef{}, err
	}
	if !secretIDRe.MatchString(secretID) || strings.Contains(secretID, "..") {
		return TenantSecretRef{}, fmt.Errorf("%w: malformed tenant secret id", ErrInvalidRef)
	}
	if name == "" || len(name) > 128 || strings.ContainsAny(name, "/\\\x00") || strings.Contains(name, "..") {
		return TenantSecretRef{}, fmt.Errorf("%w: malformed tenant secret name", ErrInvalidRef)
	}
	return TenantSecretRef{
		workspaceID: scope.workspaceID,
		secretID:    secretID,
		name:        name,
	}, nil
}

// ValidateFor checks that scope is valid, r is non-zero, and r belongs to scope.
func (r TenantSecretRef) ValidateFor(scope TenantScope) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if r.workspaceID == "" || r.secretID == "" || r.name == "" {
		return ErrInvalidRef
	}
	if subtle.ConstantTimeCompare([]byte(r.workspaceID), []byte(scope.workspaceID)) != 1 {
		return ErrCrossTenant
	}
	return nil
}

// WorkspaceID returns the bound workspace identifier.
func (r TenantSecretRef) WorkspaceID() string { return r.workspaceID }

// SecretID returns the stable secret identifier.
func (r TenantSecretRef) SecretID() string { return r.secretID }

// Name returns the logical tenant secret name.
func (r TenantSecretRef) Name() string { return r.name }

// OperatorSecretRef identifies a control-plane or deployment secret (e.g.
// worker_shared_key, db_runtime_dsn). It cannot be constructed from tenant
// references or passed to ResolveTenant.
type OperatorSecretRef struct {
	name string
}

// NewOperatorSecretRef validates a logical operator secret identifier.
func NewOperatorSecretRef(logicalName string) (OperatorSecretRef, error) {
	if !opSecretRe.MatchString(logicalName) || strings.Contains(logicalName, "..") {
		return OperatorSecretRef{}, fmt.Errorf("%w: malformed operator secret name", ErrInvalidRef)
	}
	return OperatorSecretRef{name: logicalName}, nil
}

// Valid reports whether r is a validated operator secret reference.
func (r OperatorSecretRef) Valid() bool {
	return r.name != "" && opSecretRe.MatchString(r.name) && !strings.Contains(r.name, "..")
}

// Validate returns ErrInvalidRef if r is zero-value or malformed.
func (r OperatorSecretRef) Validate() error {
	if !r.Valid() {
		return ErrInvalidRef
	}
	return nil
}

// Name returns the logical operator secret name.
func (r OperatorSecretRef) Name() string { return r.name }

// TenantAAD constructs canonical authenticated associated data binding a
// ciphertext to its owning TenantScope, resource kind, and stable resource ID.
func TenantAAD(scope TenantScope, resourceKind, resourceID string) ([]byte, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if !opSecretRe.MatchString(resourceKind) || strings.Contains(resourceKind, "..") {
		return nil, fmt.Errorf("%w: malformed resource kind", ErrInvalidRef)
	}
	if !resourceIDRe.MatchString(resourceID) || strings.Contains(resourceID, "..") {
		return nil, fmt.Errorf("%w: malformed resource id", ErrInvalidRef)
	}
	return []byte("calcside/aad/v1\x00" + scope.workspaceID + "\x00" + resourceKind + "\x00" + resourceID), nil
}
