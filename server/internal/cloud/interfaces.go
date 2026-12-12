package cloud

import (
	"context"
	"time"
)

// PutOptions configures a single runtime object write.
type PutOptions struct {
	ContentType string
	TTL         time.Duration
	MaxBytes    int64
	Metadata    map[string]string
}

// ObjectMeta describes a stored runtime object without exposing provider paths
// or backend bucket identifiers.
type ObjectMeta struct {
	ContentType string
	Size        int64
	CreatedAt   time.Time
	ExpiresAt   time.Time
	Metadata    map[string]string
}

// ObjectStore stores bounded, expiring runtime objects (such as artifact
// previews and export intermediates). Callers never provide a raw object key;
// the provider generates a random object ID inside a tenant namespace derived
// from scope.
type ObjectStore interface {
	Put(ctx context.Context, scope TenantScope, kind ObjectKind, body []byte, opts PutOptions) (ObjectRef, error)
	Get(ctx context.Context, scope TenantScope, ref ObjectRef) ([]byte, ObjectMeta, error)
	Delete(ctx context.Context, scope TenantScope, ref ObjectRef) error
	Check(ctx context.Context) error
}

// KeyProvider performs tenant-scoped authenticated encryption with versioned
// ciphertext envelopes. Implementations reject zero/malformed scopes and bind
// scope.WorkspaceID() + key version into the authenticated data so a ciphertext
// sealed for one workspace cannot be opened under another workspace.
type KeyProvider interface {
	Seal(ctx context.Context, scope TenantScope, plaintext, aad []byte) ([]byte, error)
	Open(ctx context.Context, scope TenantScope, ciphertext, aad []byte) ([]byte, error)
	ActiveKeyID(ctx context.Context) (string, error)
}

// SecretSource resolves logical deployment secrets (ResolveOperator) and
// tenant-scoped external secrets (ResolveTenant) through strictly separated
// paths so tenant code can never name operator credentials.
type SecretSource interface {
	ResolveTenant(ctx context.Context, scope TenantScope, ref TenantSecretRef) ([]byte, error)
	ResolveOperator(ctx context.Context, ref OperatorSecretRef) ([]byte, error)
}
