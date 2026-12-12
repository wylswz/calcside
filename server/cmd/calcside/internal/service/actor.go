// Package service holds the shared base for the domain services
// (cmd/calcside/internal/service/<domain>): the request actor and the typed error
// the api layer maps onto the wire error envelope.
package service

import (
	"encoding/json"

	"calcside/internal/cloud"
	"calcside/internal/store"
	"calcside/internal/types"
)

// Actor is the authenticated caller as the service layer sees it —
// derived from *auth.Principal by the api layer, never carrying the
// transport request itself.
type Actor struct {
	UserID string
	Email  string
	Kind   types.AuthKind
	// KeyID/KeySpec are set when Kind == api_key: the key that
	// authenticated and its stored instance spec (nil = full access).
	KeyID   string
	KeySpec json.RawMessage
	// KeyMaxInstances bounds live instances for a restricted key (0 = the
	// per-user limit only).
	KeyMaxInstances int
	// KeyViewOnly caps a key's ceiling at View.
	KeyViewOnly bool
	// KeyDevelop raises an application-bound key's ceiling to Configure
	// on its bound application (never publish, delete or other objects).
	KeyDevelop bool
	// KeyACL is the workspace authority of an unbound workspace key.
	// Empty keeps legacy key behavior; resource keys ignore it.
	KeyACL store.KeyACL
	// KeyBoundID binds the key to one resource — an instance or an
	// application, distinguished by id prefix; everything else is hidden.
	KeyBoundID string
	// WorkspaceID is the workspace this request acts in: a key's own
	// workspace, or the session workspace resolved by authentication
	// (personal by default).
	WorkspaceID string
	// ActiveWorkspace is the immutable server-authorized active tenant scope
	// established by the authentication layer.
	ActiveWorkspace cloud.TenantScope
}

// ActiveScope returns the authenticated active TenantScope for this actor,
// falling back to validating WorkspaceID for unit-test-constructed actors.
func (a Actor) ActiveScope() (cloud.TenantScope, error) {
	if a.ActiveWorkspace.Valid() {
		return a.ActiveWorkspace, nil
	}
	return cloud.NewTenantScope(a.WorkspaceID)
}

// ViaKey reports whether the actor authenticated by API key.
func (a Actor) ViaKey() bool { return a.Kind == types.AuthAPIKey }

// Restricted reports whether the actor is an API key carrying an
// instance spec — it may only create and use instances from that spec.
func (a Actor) Restricted() bool { return len(a.KeySpec) > 0 }

// HasWorkspaceACL reports whether the actor is an unbound key with an ACL.
func (a Actor) HasWorkspaceACL() bool {
	return a.ViaKey() && a.KeyBoundID == "" && !a.KeyACL.Empty()
}
