package config

import (
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"calcside/internal/capability"
	"calcside/internal/cloud"
	common "calcside/internal/config"
	"calcside/internal/placement"
)

// WorkerConfig is calcside-worker's configuration — a separate shape
// from the API tier's Config because the two processes share execution
// limits but nothing else.
type WorkerConfig struct {
	Addr                 string
	NodeID               string
	NodeIDFile           string
	SharedKey            string
	APIAddr              string
	AdvertiseAddr        string
	MaxInstances         int
	ReaperInterval       time.Duration
	PolicyEvalTimeout    time.Duration
	DefaultTTL           time.Duration
	MaxTTL               time.Duration
	MaxExecTimeout       time.Duration
	MaxConcurrentExecs   int
	MaxSteps             uint64
	MaxOutputBytes       int64
	ExecMemoryLimit      uint64
	NetAllowCIDRs        []*net.IPNet
	MaxNetResponseBytes  int64
	SecretsAllowHTTP     bool
	ExtCacheDir          string
	ExtFetchTimeout      time.Duration
	InstanceMemoryMax    int64
	InstanceCPUMax       string
	InstancePIDsMax      int64
	InstanceCgroupParent string
	MaxFSFiles           int
	Cloud                cloud.ProviderConfig
}

// ParseWorker parses calcside-worker's flags. Everything about limits
// and extension policy must match the API tier, or the same spec would
// behave differently depending on placement.
func ParseWorker(args []string) (WorkerConfig, error) {
	var c WorkerConfig
	fs := flag.NewFlagSet("calcside-worker", flag.ContinueOnError)
	fs.StringVar(&c.Addr, "listen", common.EnvOr("WORKER_LISTEN", ":8090"), "listen address (private network only)")
	fs.StringVar(&c.NodeID, "node-id", common.EnvOr("NODE_ID", ""), "stable node identity; takes precedence over --node-id-file")
	fs.StringVar(&c.NodeIDFile, "node-id-file", common.EnvOr("NODE_ID_FILE", ""), "file holding the stable node id; created on first boot")
	fs.StringVar(&c.SharedKey, "shared-key", common.EnvOr("WORKER_SHARED_KEY", ""), "shared HMAC secret authenticating API-worker calls (required)")
	fs.StringVar(&c.APIAddr, "api-addr", common.EnvOr("API_ADDR", ""), "API tier address (http://host:port) for node control and local ext resolution; empty disables both")
	fs.StringVar(&c.AdvertiseAddr, "advertise-addr", common.EnvOr("WORKER_ADVERTISE_ADDR", ""), "endpoint this worker registers with the API (host:port, required — the API has no static worker list)")
	fs.IntVar(&c.MaxInstances, "max-instances-per-node", common.EnvInt("MAX_INSTANCES_PER_NODE", 0), "max live instances on this node (0 = unlimited)")
	fs.DurationVar(&c.ReaperInterval, "reaper-interval", common.EnvDur("REAPER_INTERVAL", 10*time.Second), "local memory-reclaim sweep interval")
	fs.DurationVar(&c.PolicyEvalTimeout, "policy-eval-timeout", common.EnvDur("POLICY_EVAL_TIMEOUT", 100*time.Millisecond), "per-policy eval timeout")
	fs.DurationVar(&c.DefaultTTL, "default-ttl", common.EnvDur("DEFAULT_TTL", 15*time.Minute), "default instance TTL (must match API)")
	fs.DurationVar(&c.MaxTTL, "max-ttl", common.EnvDur("MAX_TTL", 24*time.Hour), "max instance TTL (must match API)")
	fs.DurationVar(&c.MaxExecTimeout, "max-exec-timeout", common.EnvDur("MAX_EXEC_TIMEOUT", 5*time.Minute), "max exec timeout (must match API)")
	fs.IntVar(&c.MaxConcurrentExecs, "max-concurrent-execs", common.EnvInt("MAX_CONCURRENT_EXECS", 64), "global exec concurrency")
	fs.Uint64Var(&c.MaxSteps, "max-steps", uint64(common.EnvInt("MAX_STEPS", 100000000)), "max starlark execution steps per exec")
	fs.Int64Var(&c.MaxOutputBytes, "max-output-bytes", int64(common.EnvInt("MAX_OUTPUT_BYTES", 4<<20)), "max captured output bytes per exec")
	fs.Uint64Var(&c.ExecMemoryLimit, "exec-memory-limit", uint64(common.EnvInt("EXEC_MEMORY_LIMIT", 2<<30)), "heap watchdog limit in bytes (0 disables)")
	var netCIDRs string
	fs.StringVar(&netCIDRs, "net-allow-cidrs", common.EnvOr("NET_ALLOW_CIDRS", ""), "comma-separated CIDRs exempt from net's private/reserved-address blocking")
	fs.Int64Var(&c.MaxNetResponseBytes, "max-net-response-bytes", int64(common.EnvInt("MAX_NET_RESPONSE_BYTES", 32<<20)), "clamp for net.max_response_bytes")
	fs.BoolVar(&c.SecretsAllowHTTP, "secrets-allow-http", common.EnvBool("SECRETS_ALLOW_HTTP", false), "allow secret injection into http:// URLs (INSECURE)")
	fs.StringVar(&c.ExtCacheDir, "ext-cache-dir", common.EnvOr("EXT_CACHE_DIR", common.DefaultExtCacheDir()), "extension fetch/resolve cache dir")
	fs.DurationVar(&c.ExtFetchTimeout, "ext-fetch-timeout", common.EnvDur("EXT_FETCH_TIMEOUT", 30*time.Second), "remote ext fetch timeout")
	fs.Int64Var(&c.InstanceMemoryMax, "instance-memory-max", int64(common.EnvInt("INSTANCE_MEMORY_MAX", 64<<20)), "per-instance memory cap in bytes (Linux cgroup v2; 0 disables)")
	fs.StringVar(&c.InstanceCPUMax, "instance-cpu-max", common.EnvOr("INSTANCE_CPU_MAX", ""), "per-instance CPU quota '<quota_us> <period_us>' (Linux cgroup v2 cpu.max; empty disables)")
	fs.Int64Var(&c.InstancePIDsMax, "instance-pids-max", int64(common.EnvInt("INSTANCE_PIDS_MAX", 64)), "per-instance process/thread cap (Linux cgroup v2 pids.max; 0 disables)")
	fs.StringVar(&c.InstanceCgroupParent, "instance-cgroup-parent", common.EnvOr("INSTANCE_CGROUP_PARENT", ""), "cgroup v2 group (relative to /sys/fs/cgroup) holding per-instance groups; empty uses this process's own group")
	fs.IntVar(&c.MaxFSFiles, "max-fs-files", common.EnvInt("MAX_FS_FILES", 10000), "server maximum for fs.max_files (files and directories combined)")
	var secretSource string
	fs.StringVar(&secretSource, "secret-source", common.EnvOr("SECRET_SOURCE", string(cloud.ProviderLocal)), "operator secret source provider: local or gcp")
	fs.StringVar(&c.Cloud.LocalOperatorDir, "secret-source-local-dir", common.EnvOr("SECRET_SOURCE_LOCAL_DIR", ""), "directory holding mounted Kubernetes operator secrets")
	fs.StringVar(&c.Cloud.GCPProject, "gcp-project", common.EnvOr("GCP_PROJECT", ""), "GCP project ID for Secret Manager (uses Workload Identity / ADC)")
	fs.StringVar(&c.Cloud.GCPSecretPrefix, "gcp-secret-prefix", common.EnvOr("GCP_SECRET_PREFIX", "calcside"), "GCP Secret Manager logical name prefix")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	c.Cloud.SecretSource = cloud.ProviderKind(secretSource)
	c.Cloud.LocalSecretEnvPrefix = "CALCSIDE_"
	c.Cloud.StaticCredentialsJSON = os.Getenv("CALCSIDE_GCP_CREDENTIALS_JSON")
	c.Cloud.StaticCredentialsFile = os.Getenv("CALCSIDE_GCP_CREDENTIALS_FILE")
	c.Cloud.StaticAccessKey = os.Getenv("CALCSIDE_CLOUD_STATIC_KEY")
	if err := c.Cloud.NormalizeAndValidate(); err != nil {
		return c, err
	}
	for _, s := range strings.Split(netCIDRs, ",") {
		if s = strings.TrimSpace(s); s != "" {
			_, n, err := net.ParseCIDR(s)
			if err != nil {
				return c, fmt.Errorf("--net-allow-cidrs: invalid CIDR %q", s)
			}
			c.NetAllowCIDRs = append(c.NetAllowCIDRs, n)
		}
	}
	if c.APIAddr == "" {
		return c, fmt.Errorf("--api-addr is required")
	}
	hasSecretBackend := c.Cloud.SecretSource == cloud.ProviderGCP || c.Cloud.LocalOperatorDir != ""
	if c.SharedKey == "" && !hasSecretBackend {
		return c, fmt.Errorf("--shared-key is required")
	}
	if c.AdvertiseAddr == "" {
		return c, fmt.Errorf("--advertise-addr is required: the API learns worker endpoints from registration")
	}
	addr, err := placement.NormalizeNodeAddr(c.AdvertiseAddr)
	if err != nil {
		return c, fmt.Errorf("--advertise-addr: %w", err)
	}
	c.AdvertiseAddr = addr
	return c, nil
}

// ExecLimits maps the worker config onto the capability server limits.
func (c WorkerConfig) ExecLimits() capability.ServerLimits {
	return capability.ServerLimits{
		DefaultTTL:          c.DefaultTTL,
		MaxTTL:              c.MaxTTL,
		MaxExecTimeout:      c.MaxExecTimeout,
		MaxSteps:            c.MaxSteps,
		MaxFSQuotaBytes:     256 << 20,
		MaxFSFiles:          c.MaxFSFiles,
		MaxOutputBytes:      c.MaxOutputBytes,
		NetAllowCIDRs:       c.NetAllowCIDRs,
		MaxNetResponseBytes: c.MaxNetResponseBytes,
		SecretsAllowHTTP:    c.SecretsAllowHTTP,
	}
}
