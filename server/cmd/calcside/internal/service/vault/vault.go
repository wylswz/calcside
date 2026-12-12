// Package vault implements per-user secrets: name/domain validation,
// sealing via the secrets cipher, and ownership checks. All operations
// require a session actor; a nil cipher disables the vault (503).
package vault

import (
	"context"
	"errors"
	"fmt"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/vaultcipher"
	"calcside/internal/cloud"
	"calcside/internal/secrets"
	"calcside/internal/store"
	"calcside/internal/types"
)

type Service struct {
	st                     store.Store
	cipher                 *vaultcipher.Cipher
	access                 *access.Checker
	maxSecretsPerWorkspace int
}

func New(st store.Store, cipher *vaultcipher.Cipher, ac *access.Checker) *Service {
	return &Service{st: st, cipher: cipher, access: ac, maxSecretsPerWorkspace: store.DefaultMaxSecretsPerWorkspace}
}

// SetMaxSecretsPerWorkspace overrides the workspace secret count limit.
func (s *Service) SetMaxSecretsPerWorkspace(n int) { s.maxSecretsPerWorkspace = n }

// Enabled reports whether the vault has a cipher (reported by
// /api/v1/auth/config as "secrets").
func (s *Service) Enabled() bool { return s.cipher != nil }

func (s *Service) ready(ctx context.Context, a service.Actor) error {
	if err := s.access.Workspace(ctx, a, a.WorkspaceID, access.Configure); err != nil {
		var se *service.Error
		if errors.As(err, &se) && se.Code == types.ErrCodeNotFound {
			return se // hidden resources stay hidden (int_-bound keys)
		}
		// Same message as the API-keys gate: the wire contract reuses
		// it for secrets even though the wording mentions keys.
		return service.Forbidden("session required to manage API keys")
	}
	if s.cipher == nil {
		return service.Errf(types.ErrCodeSecretsDisabled, "secrets vault disabled (no --secret-key)")
	}
	return nil
}

func (s *Service) List(ctx context.Context, a service.Actor) ([]*store.Secret, error) {
	if err := s.ready(ctx, a); err != nil {
		return nil, err
	}
	lst, err := s.st.ListSecrets(ctx, a.WorkspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	if lst == nil {
		lst = []*store.Secret{}
	}
	return lst, nil
}

func validateSecretInput(name, value string, domains []string) error {
	if !secrets.ValidName(name) {
		return fmt.Errorf("invalid secret name %q (want [A-Z_][A-Z0-9_])", name)
	}
	if len(value) == 0 {
		return fmt.Errorf("value required")
	}
	if len(value) > secrets.MaxValueBytes {
		return fmt.Errorf("value exceeds %d bytes", secrets.MaxValueBytes)
	}
	if len(domains) == 0 {
		return fmt.Errorf("allowed_domains required (specify at least one host or domain)")
	}
	if _, err := secrets.ValidateDomains(domains); err != nil {
		return err
	}
	return nil
}

func (s *Service) Create(ctx context.Context, a service.Actor, name, value string, domains []string) (*store.Secret, error) {
	if err := s.ready(ctx, a); err != nil {
		return nil, err
	}
	if err := validateSecretInput(name, value, domains); err != nil {
		return nil, service.Errf(types.ErrCodeBadSecret, "%s", err.Error())
	}
	if s.maxSecretsPerWorkspace > 0 {
		n, err := s.st.CountWorkspaceSecrets(ctx, a.WorkspaceID)
		if err != nil {
			return nil, service.Internal(err)
		}
		if n >= s.maxSecretsPerWorkspace {
			return nil, service.Errf(types.ErrCodeTooMany, "workspace secret limit reached")
		}
	}
	scope, err := cloud.NewTenantScope(a.WorkspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	aad, err := cloud.TenantAAD(scope, "vault-secret", "sec:"+name)
	if err != nil {
		return nil, service.Internal(err)
	}
	ct, err := s.cipher.SealScoped(ctx, scope, []byte(value), aad)
	if err != nil {
		return nil, service.Internal(err)
	}
	sec := &store.Secret{UserID: a.UserID, WorkspaceID: a.WorkspaceID, Name: name, Ciphertext: ct, AllowedDomains: domains}
	if err := s.st.CreateSecret(ctx, sec); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("secret with that name already exists")
		}
		return nil, service.Internal(err)
	}
	return sec, nil
}

func (s *Service) Update(ctx context.Context, a service.Actor, id string, value *string, domains *[]string) (*store.Secret, error) {
	if err := s.ready(ctx, a); err != nil {
		return nil, err
	}
	sec, err := s.access.Secret(ctx, a, id, access.Configure)
	if err != nil {
		return nil, err
	}
	if value != nil {
		if len(*value) == 0 || len(*value) > secrets.MaxValueBytes {
			return nil, service.Errf(types.ErrCodeBadSecret, "value must be 1..16KiB")
		}
		scope, err := cloud.NewTenantScope(sec.WorkspaceID)
		if err != nil {
			return nil, service.Internal(err)
		}
		aad, err := cloud.TenantAAD(scope, "vault-secret", "sec:"+sec.Name)
		if err != nil {
			return nil, service.Internal(err)
		}
		ct, err := s.cipher.SealScoped(ctx, scope, []byte(*value), aad)
		if err != nil {
			return nil, service.Internal(err)
		}
		sec.Ciphertext = ct
	}
	if domains != nil {
		if len(*domains) == 0 {
			return nil, service.Errf(types.ErrCodeBadSecret, "allowed_domains required (specify at least one host or domain)")
		}
		if _, err := secrets.ValidateDomains(*domains); err != nil {
			return nil, service.Errf(types.ErrCodeBadSecret, "%s", err.Error())
		}
		sec.AllowedDomains = *domains
	}
	if err := s.st.UpdateSecret(ctx, sec); err != nil {
		return nil, service.Internal(err)
	}
	return sec, nil
}

func (s *Service) Delete(ctx context.Context, a service.Actor, id string) error {
	if err := s.ready(ctx, a); err != nil {
		return err
	}
	sec, err := s.access.Secret(ctx, a, id, access.Configure)
	if err != nil {
		return err
	}
	if err := s.st.DeleteSecret(ctx, sec.WorkspaceID, sec.ID); err != nil {
		return service.Internal(err)
	}
	return nil
}

// WithStore returns a clone bound to a different store — same cipher,
// a fresh access checker over st — for transaction-rebound boundaries.
func (s *Service) WithStore(st store.Store) *Service {
	return &Service{st: st, cipher: s.cipher, access: access.New(st)}
}
