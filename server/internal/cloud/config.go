package cloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ProviderKind identifies a cloud-resource provider implementation.
type ProviderKind string

const (
	ProviderLocal ProviderKind = "local"
	ProviderGCP   ProviderKind = "gcp"
)

var (
	// ErrConfig indicates invalid, unknown, or inconsistent provider configuration.
	ErrConfig = errors.New("cloud: invalid provider configuration")

	gcsBucketRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,220}[a-z0-9]$`)
	gcpProjectRe = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	gcpKMSKeyRe  = regexp.MustCompile(`^projects/[a-zA-Z0-9._-]+/locations/[a-zA-Z0-9_-]+/keyRings/[a-zA-Z0-9_-]+/cryptoKeys/[a-zA-Z0-9_-]+$`)
	gcpPrefixRe  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,47}$`)
)

// Default runtime object limits applied when config fields are omitted.
const (
	DefaultObjectMaxBytes int64         = 16 << 20 // 16 MiB
	DefaultObjectMaxCount int           = 4096
	DefaultObjectTTL      time.Duration = 15 * time.Minute
	MaxObjectTTL          time.Duration = 24 * time.Hour
)

// ProviderConfig selects and configures object-storage, key-management and
// secret-source providers. Static cloud credential fields exist solely to
// detect and reject misconfigured long-lived keys with a clear diagnostic.
type ProviderConfig struct {
	ObjectStoreProvider ProviderKind
	KeyProvider         ProviderKind
	SecretSource        ProviderKind

	// Local provider settings.
	LocalObjectDir       string
	ObjectMaxBytes       int64
	ObjectMaxCount       int
	LocalOperatorDir     string
	LocalTenantSecretDir string
	LocalSecretEnvPrefix string

	// GCP provider settings (authenticated exclusively via ADC / Workload Identity).
	GCPProject      string
	GCPBucket       string
	GCPKMSKeyName   string
	GCPSecretPrefix string

	// Explicitly rejected static-credential settings. Any non-empty value fails
	// validation and directs the operator to managed identity.
	StaticCredentialsJSON string
	StaticCredentialsFile string
	StaticAccessKey       string
}

// ParseProviderKind parses and validates an explicit provider name. Empty
// strings default to ProviderLocal.
func ParseProviderKind(raw string) (ProviderKind, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return ProviderLocal, nil
	}
	switch ProviderKind(v) {
	case ProviderLocal, ProviderGCP:
		return ProviderKind(v), nil
	default:
		return "", fmt.Errorf("%w: unsupported provider %q (supported: local, gcp)", ErrConfig, raw)
	}
}

// NormalizeAndValidate applies safe defaults and validates every provider
// selection and dependency. It fails closed on unknown providers, missing
// required settings, path traversal, or static cloud credentials.
func (c *ProviderConfig) NormalizeAndValidate() error {
	var err error
	if c.ObjectStoreProvider, err = ParseProviderKind(string(c.ObjectStoreProvider)); err != nil {
		return fmt.Errorf("object store: %w", err)
	}
	if c.KeyProvider, err = ParseProviderKind(string(c.KeyProvider)); err != nil {
		return fmt.Errorf("key provider: %w", err)
	}
	if c.SecretSource, err = ParseProviderKind(string(c.SecretSource)); err != nil {
		return fmt.Errorf("secret source: %w", err)
	}

	if c.ObjectMaxBytes <= 0 {
		c.ObjectMaxBytes = DefaultObjectMaxBytes
	}
	if c.ObjectMaxCount <= 0 {
		c.ObjectMaxCount = DefaultObjectMaxCount
	}
	if c.GCPSecretPrefix == "" {
		c.GCPSecretPrefix = "calcside"
	}

	if c.StaticCredentialsJSON != "" || c.StaticCredentialsFile != "" || c.StaticAccessKey != "" {
		return fmt.Errorf("%w: static cloud access keys are forbidden; configure managed identity / Workload Identity instead", ErrConfig)
	}

	usesGCP := c.ObjectStoreProvider == ProviderGCP || c.KeyProvider == ProviderGCP || c.SecretSource == ProviderGCP
	if usesGCP {
		if err := rejectStaticGCPCredentialEnv(os.Getenv); err != nil {
			return err
		}
	}

	switch c.ObjectStoreProvider {
	case ProviderLocal:
		if c.LocalObjectDir != "" {
			if err := validateLocalDir("object store local dir", c.LocalObjectDir); err != nil {
				return err
			}
		}
	case ProviderGCP:
		if !gcsBucketRe.MatchString(c.GCPBucket) || strings.Contains(c.GCPBucket, "..") {
			return fmt.Errorf("%w: gcp object store requires a valid bucket name", ErrConfig)
		}
	}

	switch c.KeyProvider {
	case ProviderLocal:
		// Key material is validated when constructing the local KeyProvider.
	case ProviderGCP:
		if !gcpKMSKeyRe.MatchString(c.GCPKMSKeyName) {
			return fmt.Errorf("%w: gcp key provider requires a Cloud KMS cryptoKey resource name (projects/.../locations/.../keyRings/.../cryptoKeys/...)", ErrConfig)
		}
	}

	switch c.SecretSource {
	case ProviderLocal:
		if c.LocalOperatorDir != "" {
			if err := validateLocalDir("local operator secret dir", c.LocalOperatorDir); err != nil {
				return err
			}
		}
		if c.LocalTenantSecretDir != "" {
			if err := validateLocalDir("local tenant secret dir", c.LocalTenantSecretDir); err != nil {
				return err
			}
		}
		if c.LocalOperatorDir != "" && c.LocalTenantSecretDir != "" {
			opClean := filepath.Clean(c.LocalOperatorDir)
			tenClean := filepath.Clean(c.LocalTenantSecretDir)
			if opClean == tenClean || strings.HasPrefix(tenClean, opClean+string(filepath.Separator)) || strings.HasPrefix(opClean, tenClean+string(filepath.Separator)) {
				return fmt.Errorf("%w: local operator and tenant secret directories must be disjoint", ErrConfig)
			}
		}
	case ProviderGCP:
		if !gcpProjectRe.MatchString(c.GCPProject) {
			return fmt.Errorf("%w: gcp secret source requires a valid GCP project id", ErrConfig)
		}
		if !gcpPrefixRe.MatchString(c.GCPSecretPrefix) {
			return fmt.Errorf("%w: gcp secret prefix must be alphanumeric with optional - or _", ErrConfig)
		}
	}

	return nil
}

func validateLocalDir(label, dir string) error {
	if strings.TrimSpace(dir) == "" || strings.ContainsRune(dir, '\x00') {
		return fmt.Errorf("%w: %s is invalid", ErrConfig, label)
	}
	for _, seg := range strings.Split(filepath.ToSlash(dir), "/") {
		if seg == ".." {
			return fmt.Errorf("%w: %s must not contain parent directory traversal", ErrConfig, label)
		}
	}
	return nil
}

// rejectStaticGCPCredentialEnv rejects long-lived service account key files or
// JSON blobs in environment variables when GCP providers are enabled. External
// account (Workload Identity Federation) credential configs remain allowed.
func rejectStaticGCPCredentialEnv(getenv func(string) string) error {
	for _, k := range []string{
		"CALCSIDE_GCP_CREDENTIALS_JSON",
		"CALCSIDE_GCP_CREDENTIALS_FILE",
		"CALCSIDE_CLOUD_STATIC_KEY",
		"AWS_SECRET_ACCESS_KEY",
	} {
		if strings.TrimSpace(getenv(k)) != "" {
			return fmt.Errorf("%w: %s is forbidden; use Workload Identity / managed identity instead of static keys", ErrConfig, k)
		}
	}
	if gac := strings.TrimSpace(getenv("GOOGLE_APPLICATION_CREDENTIALS")); gac != "" {
		raw, err := os.ReadFile(gac)
		if err != nil {
			return fmt.Errorf("%w: GOOGLE_APPLICATION_CREDENTIALS cannot be read; remove static key configuration and use Workload Identity", ErrConfig)
		}
		var doc struct {
			Type       string `json:"type"`
			PrivateKey string `json:"private_key"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%w: GOOGLE_APPLICATION_CREDENTIALS is not a valid credential config; use Workload Identity", ErrConfig)
		}
		if doc.Type == "service_account" || doc.PrivateKey != "" {
			return fmt.Errorf("%w: static service_account keys in GOOGLE_APPLICATION_CREDENTIALS are forbidden; configure Workload Identity instead", ErrConfig)
		}
	}
	return nil
}
