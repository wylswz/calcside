package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"calcside/cmd/calcside-worker/internal/apiclient"
	"calcside/cmd/calcside-worker/internal/config"
	"calcside/cmd/calcside-worker/internal/controlclient"
	"calcside/cmd/calcside-worker/internal/extcache"
	"calcside/internal/cloud"
	cloudgcp "calcside/internal/cloud/gcp"
	"calcside/internal/node"
	"calcside/internal/nodeagent"
	"calcside/internal/observability"
	"calcside/internal/runtime"
	"calcside/internal/runtime/remote"
	"calcside/internal/runtime/subproc"
)

type workerApp struct {
	Agent        *nodeagent.Agent
	Server       *http.Server
	NodeID       string
	SecretSource cloud.SecretSource
}

type workerSharedKey string

func provideSecretSource(ctx context.Context, cfg config.WorkerConfig) (cloud.SecretSource, error) {
	c := cfg.Cloud
	if err := c.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	switch c.SecretSource {
	case cloud.ProviderGCP:
		return cloudgcp.NewSecretSource(ctx, cloudgcp.SecretSourceOptions{
			Project: c.GCPProject,
			Prefix:  c.GCPSecretPrefix,
		})
	default:
		envPrefix := c.LocalSecretEnvPrefix
		if envPrefix == "" && c.LocalOperatorDir == "" {
			envPrefix = "CALCSIDE_"
		}
		return cloud.NewLocalSecretSource(cloud.LocalSecretSourceOptions{
			OperatorDir: c.LocalOperatorDir,
			TenantDir:   c.LocalTenantSecretDir,
			EnvPrefix:   envPrefix,
		})
	}
}

func provideWorkerSharedKey(ctx context.Context, cfg config.WorkerConfig, secretSrc cloud.SecretSource) (workerSharedKey, error) {
	if cfg.SharedKey != "" {
		return workerSharedKey(cfg.SharedKey), nil
	}
	if cfg.Cloud.SecretSource == cloud.ProviderGCP || cfg.Cloud.LocalOperatorDir != "" {
		vals, err := cloud.RequireOperatorSecrets(ctx, secretSrc, "worker_shared_key")
		if err != nil {
			return "", fmt.Errorf("--shared-key / worker_shared_key: %w", err)
		}
		return workerSharedKey(vals["worker_shared_key"]), nil
	}
	return "", fmt.Errorf("--shared-key is required: an unauthenticated worker is an open execution endpoint")
}

func provideNodeID(cfg config.WorkerConfig, wk workerSharedKey) (string, error) {
	if wk == "" {
		return "", fmt.Errorf("--shared-key is required: an unauthenticated worker is an open execution endpoint")
	}
	if cfg.APIAddr == "" {
		return "", fmt.Errorf("--api-addr is required: the worker only reports back over node control")
	}
	if cfg.AdvertiseAddr == "" {
		return "", fmt.Errorf("--advertise-addr is required: the API learns worker endpoints from registration")
	}
	id, err := nodeID(cfg)
	if err != nil {
		return "", err
	}
	slog.Info("worker identity", "node_id", id)
	return id, nil
}

func provideNodeConfig(cfg config.WorkerConfig) node.Config {
	ncfg := node.Config{
		Limits:             cfg.ExecLimits(),
		ExtCacheDir:        extArtifactDir(cfg),
		ExtFetchTimeout:    cfg.ExtFetchTimeout,
		MaxConcurrentExecs: cfg.MaxConcurrentExecs,
		ExecMemoryLimit:    cfg.ExecMemoryLimit,
		EvalTimeout:        cfg.PolicyEvalTimeout,
		MaxInstances:       cfg.MaxInstances,
		ReapInterval:       cfg.ReaperInterval,
	}
	ncfg.ExtSourceResolver = extcache.CacheResolver(extArtifactDir(cfg))
	return ncfg
}

// boundedClient clamps every API callback response body so the
// generated parser never sees an unbounded payload.
type boundedClient struct{ inner *http.Client }

func (b *boundedClient) Do(req *http.Request) (*http.Response, error) {
	inner := b.inner
	if inner == nil {
		inner = http.DefaultClient
	}
	resp, err := inner.Do(req)
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, 2<<20)
	return resp, nil
}

// extArtifactDir is shared by the parent fetch cache and child resolvers.
func extArtifactDir(cfg config.WorkerConfig) string {
	return filepath.Join(cfg.ExtCacheDir, "artifacts")
}

func provideRuntime(cfg config.WorkerConfig, ncfg node.Config, ext *extcache.Cache) (runtime.Runtime, func(), error) {
	sup, err := subproc.New(subproc.Options{
		Child:              subproc.ChildConfig{Node: ncfg},
		MaxInstances:       cfg.MaxInstances,
		MaxConcurrentExecs: cfg.MaxConcurrentExecs,
		ReapInterval:       cfg.ReaperInterval,
		MemoryMax:          cfg.InstanceMemoryMax,
		CPUMax:             cfg.InstanceCPUMax,
		PIDsMax:            cfg.InstancePIDsMax,
		CgroupParent:       cfg.InstanceCgroupParent,
	})
	if err != nil {
		return nil, nil, err
	}
	sup.StartReaper()
	return extcache.WithRuntime(sup, ext), sup.Close, nil
}

// provideExtCache builds the synchronous extension artifact cache.
// Fetch runs inline on a cache miss, never during worker startup.
func provideExtCache(cfg config.WorkerConfig, wk workerSharedKey, nodeID string) (*extcache.Cache, error) {
	fetch := extcache.Fetch(func(ctx context.Context, source, sum string) (map[string][]byte, string, error) {
		if cfg.APIAddr == "" {
			return nil, "", fmt.Errorf("ext: api unavailable")
		}
		client, err := apiclient.NewClientWithResponses(strings.TrimSuffix(cfg.APIAddr, "/"),
			apiclient.WithHTTPClient(&boundedClient{}),
			apiclient.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
				remote.SignRequest([]byte(wk), nodeID, req, nil, time.Now())
				return nil
			}))
		if err != nil {
			return nil, "", fmt.Errorf("ext: bad api addr: %w", err)
		}
		resp, err := client.ExtTreeWithResponse(ctx, &apiclient.ExtTreeParams{Path: source, Sum: sum})
		if err != nil {
			return nil, "", fmt.Errorf("ext: fetch failed")
		}
		if resp.JSON200 == nil {
			// fixed message only — the API error envelope body is
			// not trusted content for worker logs.
			return nil, "", fmt.Errorf("ext: fetch rejected")
		}
		return resp.JSON200.Files, resp.JSON200.Sum, nil
	})
	return extcache.New(extArtifactDir(cfg), fetch, cfg.ExtFetchTimeout)
}

// provideServingAgent runs the node agent against the API's control
// plane; --api-addr is required, so every worker self-registers.
func provideServingAgent(cfg config.WorkerConfig, wk workerSharedKey, nodeID string, rt runtime.Runtime) (*nodeagent.Agent, error) {
	ctl, err := controlclient.New(cfg.APIAddr, nodeID, []byte(wk), nil)
	if err != nil {
		return nil, err
	}
	boot := "boot_" + randHex(16)
	cap := cfg.MaxInstances
	if cap <= 0 {
		cap = 128
	}
	if cap > 4096 {
		cap = 4096
	}
	slog.Info("serving node boot", "node_id", nodeID, "boot_id", boot)
	return nodeagent.New(nodeagent.Options{
		Control: ctl, Runtime: rt, NodeID: nodeID, BootID: boot,
		Capacity: cap, AdvertiseAddr: cfg.AdvertiseAddr,
	})
}

func provideServer(cfg config.WorkerConfig, wk workerSharedKey, rt runtime.Runtime, agent *nodeagent.Agent) *http.Server {
	// /healthz is liveness — the process is up. /readyz is readiness —
	// the node agent has confirmed API registration/heartbeat, which is
	// what placement actually needs; a merely-alive worker that never
	// registered must not look ready. Neither endpoint calls the API.
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if agent != nil && agent.Ready() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	mux.Handle("/metrics", observability.DefaultMetrics.Handler())
	mux.Handle("/", remote.NewHandler(rt, []byte(wk)))

	return &http.Server{
		Addr:              cfg.Addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// WriteTimeout must exceed the longest exec, or the server
		// truncates responses mid-flight.
		WriteTimeout:   cfg.MaxExecTimeout + 30*time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
	}
}
