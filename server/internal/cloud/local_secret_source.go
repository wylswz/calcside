package cloud

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LocalSecretSourceOptions configures local Kubernetes Secret file mounts and
// optional environment-backed operator secrets for local development.
// OperatorDir and TenantDir MUST be disjoint; environment fallback applies
// strictly to operator secrets and never to tenant secrets.
type LocalSecretSourceOptions struct {
	OperatorDir string
	TenantDir   string
	EnvPrefix   string
	EnvLookup   func(string) (string, bool)
}

// LocalSecretSource resolves operator secrets from mounted Kubernetes Secret
// files (with optional dev env fallback) and tenant secrets from an isolated
// tenant-namespaced directory.
type LocalSecretSource struct {
	operatorDir string
	tenantDir   string
	envPrefix   string
	envLookup   func(string) (string, bool)
}

// NewLocalSecretSource validates directories and returns a LocalSecretSource.
func NewLocalSecretSource(opts LocalSecretSourceOptions) (*LocalSecretSource, error) {
	if opts.OperatorDir != "" {
		if err := validateLocalDir("local operator secret dir", opts.OperatorDir); err != nil {
			return nil, err
		}
	}
	if opts.TenantDir != "" {
		if err := validateLocalDir("local tenant secret dir", opts.TenantDir); err != nil {
			return nil, err
		}
	}
	if opts.OperatorDir != "" && opts.TenantDir != "" {
		op := filepath.Clean(opts.OperatorDir)
		ten := filepath.Clean(opts.TenantDir)
		if op == ten || strings.HasPrefix(ten, op+string(filepath.Separator)) || strings.HasPrefix(op, ten+string(filepath.Separator)) {
			return nil, fmt.Errorf("%w: local operator and tenant secret directories must be disjoint", ErrConfig)
		}
	}
	lookup := opts.EnvLookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return &LocalSecretSource{
		operatorDir: cleanIfNonEmpty(opts.OperatorDir),
		tenantDir:   cleanIfNonEmpty(opts.TenantDir),
		envPrefix:   opts.EnvPrefix,
		envLookup:   lookup,
	}, nil
}

func cleanIfNonEmpty(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// ResolveOperator reads a deployment/control-plane secret from OperatorDir
// (Kubernetes Secret volume mount) or, if configured, from EnvPrefix + NAME.
func (s *LocalSecretSource) ResolveOperator(ctx context.Context, ref OperatorSecretRef) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	if s.operatorDir != "" {
		p := filepath.Join(s.operatorDir, ref.Name())
		b, err := os.ReadFile(p)
		if err == nil {
			val := bytes.TrimRight(b, "\r\n")
			if len(val) > 0 {
				return val, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: cannot read operator secret %q", ErrProvider, ref.Name())
		}
	}
	if s.envPrefix != "" {
		envKey := s.envPrefix + strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(ref.Name()))
		if v, ok := s.envLookup(envKey); ok {
			val := strings.TrimRight(v, "\r\n")
			if val != "" {
				return []byte(val), nil
			}
		}
	}
	return nil, fmt.Errorf("%w: missing required operator secret %q", ErrNotFound, ref.Name())
}

// ResolveTenant reads a workspace-scoped secret from TenantDir/<namespace>/<secretID>.
// It never falls back to OperatorDir or environment variables.
func (s *LocalSecretSource) ResolveTenant(ctx context.Context, scope TenantScope, ref TenantSecretRef) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ref.ValidateFor(scope); err != nil {
		return nil, err
	}
	if s.tenantDir == "" {
		return nil, ErrNotFound
	}
	p := filepath.Join(s.tenantDir, scope.Namespace(), ref.SecretID())
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, ErrProvider
	}
	return b, nil
}

// RequireOperatorSecrets resolves every required logical operator secret at
// startup before serving traffic. Missing secrets fail closed and name the
// missing logical secret without exposing any values or host paths.
func RequireOperatorSecrets(ctx context.Context, src SecretSource, logicalNames ...string) (map[string][]byte, error) {
	if src == nil {
		return nil, fmt.Errorf("%w: secret source is nil", ErrConfig)
	}
	out := make(map[string][]byte, len(logicalNames))
	for _, name := range logicalNames {
		ref, err := NewOperatorSecretRef(name)
		if err != nil {
			return nil, err
		}
		val, err := src.ResolveOperator(ctx, ref)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, fmt.Errorf("%w: missing required secret %q", ErrNotFound, name)
			}
			return nil, err
		}
		if len(val) == 0 {
			return nil, fmt.Errorf("%w: empty required secret %q", ErrNotFound, name)
		}
		out[name] = val
	}
	return out, nil
}
