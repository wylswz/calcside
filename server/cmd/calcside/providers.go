package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"calcside/cmd/calcside/internal/api"
	"calcside/cmd/calcside/internal/artifact"
	"calcside/cmd/calcside/internal/audit"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/config"
	"calcside/cmd/calcside/internal/extensions"
	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/guardrails"
	mcpapi "calcside/cmd/calcside/internal/mcp"
	"calcside/cmd/calcside/internal/render"
	"calcside/cmd/calcside/internal/scheduler"
	"calcside/cmd/calcside/internal/service/access"
	appsvc "calcside/cmd/calcside/internal/service/application"
	modsvc "calcside/cmd/calcside/internal/service/module"
	policysvc "calcside/cmd/calcside/internal/service/policy"
	"calcside/cmd/calcside/internal/service/retention"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/cmd/calcside/internal/service/serving"
	"calcside/cmd/calcside/internal/service/vault"
	"calcside/cmd/calcside/internal/vaultcipher"
	"calcside/internal/capability"
	capext "calcside/internal/capability/ext"
	capfs "calcside/internal/capability/fs"
	capio "calcside/internal/capability/io"
	capnet "calcside/internal/capability/net"
	"calcside/internal/cloud"
	cloudgcp "calcside/internal/cloud/gcp"
	"calcside/internal/observability"
	"calcside/internal/placement"
	"calcside/internal/runtime"
	"calcside/internal/runtime/worker"
	"calcside/internal/store"
	webpkg "calcside/webdist"
)

// InternalServer is the cluster-internal HTTP listener serving /internal/v1/*
// (worker registration, sync, prepare, ext tree callbacks) and /healthz.
type InternalServer struct {
	*http.Server
}

// ReadyState tracks API dependency readiness and graceful shutdown draining.
type ReadyState struct {
	draining atomic.Bool
	st       store.Store
	objStore cloud.ObjectStore
}

// SetDraining immediately marks the API unready so load balancers stop sending
// new traffic during SIGTERM shutdown.
func (r *ReadyState) SetDraining() {
	if r != nil {
		r.draining.Store(true)
	}
}

// Check verifies the process is not draining and required DB + object-store
// dependencies are reachable.
func (r *ReadyState) Check(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if r.draining.Load() {
		return errors.New("draining")
	}
	if pinger, ok := r.st.(interface{ Ping(context.Context) error }); ok {
		if err := pinger.Ping(ctx); err != nil {
			return fmt.Errorf("database unready: %w", err)
		}
	}
	if r.objStore != nil {
		if err := r.objStore.Check(ctx); err != nil {
			observability.DefaultMetrics.IncObjectStoreError()
			return fmt.Errorf("object store unready: %w", err)
		}
	}
	return nil
}

type application struct {
	Server   *http.Server
	Internal *InternalServer
	Ready    *ReadyState
	Sandbox  *sandbox.Service
	// Serving is the persistent-instance scheduler.
	Serving *serving.Service
	// Runs is the EP-0016 durable-run dispatcher.
	Runs         *runsvc.Service
	Retention    *retention.Worker
	ObjectStore  cloud.ObjectStore
	KeyProvider  cloud.KeyProvider
	SecretSource cloud.SecretSource
}

type workerKey string

func provideSecretSource(ctx context.Context, cfg config.Config) (cloud.SecretSource, error) {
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

func provideWorkerKey(ctx context.Context, cfg config.Config, secretSrc cloud.SecretSource) (workerKey, error) {
	if cfg.WorkerKey != "" {
		return workerKey(cfg.WorkerKey), nil
	}
	if cfg.Cloud.SecretSource == cloud.ProviderGCP || cfg.Cloud.LocalOperatorDir != "" {
		vals, err := cloud.RequireOperatorSecrets(ctx, secretSrc, "worker_shared_key")
		if err != nil {
			return "", fmt.Errorf("worker shared key: %w", err)
		}
		return workerKey(vals["worker_shared_key"]), nil
	}
	return "", fmt.Errorf("--worker-key is required")
}

func provideObjectStore(ctx context.Context, cfg config.Config) (cloud.ObjectStore, func(), error) {
	c := cfg.Cloud
	if err := c.NormalizeAndValidate(); err != nil {
		return nil, nil, err
	}
	switch c.ObjectStoreProvider {
	case cloud.ProviderGCP:
		st, err := cloudgcp.NewObjectStore(ctx, cloudgcp.ObjectStoreOptions{
			Bucket:   c.GCPBucket,
			MaxBytes: c.ObjectMaxBytes,
			MaxCount: c.ObjectMaxCount,
		})
		if err != nil {
			return nil, nil, err
		}
		return st, func() {}, nil
	default:
		dir := c.LocalObjectDir
		cleanup := func() {}
		if dir == "" {
			tmp, err := os.MkdirTemp("", "calcside-objects-*")
			if err != nil {
				return nil, nil, fmt.Errorf("local object store temp dir: %w", err)
			}
			dir = tmp
			cleanup = func() { _ = os.RemoveAll(tmp) }
		}
		st, err := cloud.NewLocalObjectStore(cloud.LocalObjectStoreOptions{
			Dir:      dir,
			MaxBytes: c.ObjectMaxBytes,
			MaxCount: c.ObjectMaxCount,
		})
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		return st, cleanup, nil
	}
}

func provideKeyProvider(ctx context.Context, cfg config.Config, secretSrc cloud.SecretSource) (cloud.KeyProvider, error) {
	c := cfg.Cloud
	if err := c.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	switch c.KeyProvider {
	case cloud.ProviderGCP:
		return cloudgcp.NewKMSKeyProvider(ctx, cloudgcp.KMSKeyProviderOptions{
			KeyName: c.GCPKMSKeyName,
		})
	default:
		keyB64 := cfg.SecretKey
		if keyB64 == "" && (c.SecretSource == cloud.ProviderGCP || c.LocalOperatorDir != "") && secretSrc != nil {
			if ref, err := cloud.NewOperatorSecretRef("secret_key"); err == nil {
				if v, err := secretSrc.ResolveOperator(ctx, ref); err == nil && len(v) > 0 {
					keyB64 = string(v)
				}
			}
		}
		if keyB64 == "" {
			return nil, nil
		}
		kp, err := cloud.NewLocalKeyProviderFromBase64(cloud.DefaultLocalKeyID, map[string]string{
			cloud.DefaultLocalKeyID: keyB64,
		})
		if err != nil {
			return nil, fmt.Errorf("--secret-key: %w", err)
		}
		return kp, nil
	}
}

func provideStore(ctx context.Context, cfg config.Config) (store.Store, func(), error) {
	st, err := store.OpenWithOptions(ctx, cfg.Store, cfg.DSN, cfg.DBPool())
	if err != nil {
		return nil, nil, fmt.Errorf("open store: %w", err)
	}
	return st, func() { _ = st.Close() }, nil
}

func provideRecorder(st store.Store) (*audit.Recorder, func()) {
	rec := audit.NewRecorder(st)
	return rec, rec.Close
}

func provideRetention(cfg config.Config, st store.Store) *retention.Worker {
	return retention.New(st, cfg.RetentionPolicy())
}

func provideCipher(ctx context.Context, cfg config.Config, kp cloud.KeyProvider, secretSrc cloud.SecretSource) (*vaultcipher.Cipher, error) {
	if kp == nil {
		slog.Warn("secrets vault disabled (no --secret-key or key provider)")
		return nil, nil
	}
	legacyB64 := cfg.SecretKey
	if legacyB64 == "" && (cfg.Cloud.SecretSource == cloud.ProviderGCP || cfg.Cloud.LocalOperatorDir != "") && secretSrc != nil {
		if ref, err := cloud.NewOperatorSecretRef("secret_key"); err == nil {
			if v, err := secretSrc.ResolveOperator(ctx, ref); err == nil && len(v) > 0 {
				legacyB64 = string(v)
			}
		}
	}
	cipher, err := vaultcipher.NewCipherWithProvider(kp, legacyB64)
	if err != nil {
		return nil, fmt.Errorf("--secret-key: %w", err)
	}
	return cipher, nil
}

func provideLimits(cfg config.Config) capability.ServerLimits {
	if len(cfg.NetAllowCIDRs) > 0 {
		slog.Warn("net: private/reserved address blocking relaxed", "cidrs", cfg.NetAllowCIDRs)
	}
	return cfg.ExecLimits()
}

// provideExtRepo builds the API extension artifact repository: source
// policy + captured immutable trees, resolved from cache.
func provideExtRepo(cfg config.Config, st store.Store) (*extensions.Repository, error) {
	return extensions.NewRepository(st, capext.Options{
		AllowSources: cfg.ExtAllowSources,
		LocalRoots:   cfg.ExtLocalRoots,
		CacheDir:     cfg.ExtCacheDir,
		FetchTimeout: cfg.ExtFetchTimeout,
	})
}

// provideRegistry builds the capability registry directly from the
// factories — spec validation uses the immutable artifact resolver.
func provideRegistry(repo *extensions.Repository) *capability.Registry {
	reg := capability.NewRegistry()
	reg.Register(capfs.Factory())
	reg.Register(capnet.Factory())
	reg.Register(capio.Factory())
	reg.Register(capext.Factory(repo.Options()))
	return reg
}

// provideScheduler builds the placement authority used by fresh
// instance placement and persistent reconcile passes. Membership is
// always the store's self-registered serving_nodes — there is no
// static worker list.
func provideScheduler(cfg config.Config, st store.Store) (*scheduler.Scheduler, error) {
	slog.Info("remote execution tier", "membership", "self-registered")
	return scheduler.New(scheduler.Options{
		Store:         st,
		LeaseDuration: 30 * time.Second, NodeTTL: 45 * time.Second,
	})
}

func provideRuntime(wk workerKey, st store.Store, sch *scheduler.Scheduler) (runtime.Runtime, func(), error) {
	// The API tier never executes code — every call forwards to a
	// remote worker node; --worker-key is required and workers
	// self-register their endpoints. Node membership always comes from
	// the scheduler so a new worker is eligible without any API
	// config reload.
	if wk == "" {
		return nil, nil, fmt.Errorf("--worker-key is required")
	}
	client := worker.NewClient(
		[]byte(wk),
		"api",
		sch,
		sch.Nodes,
		func(ctx context.Context, id string) (*placement.Binding, error) {
			if strings.HasPrefix(id, string(store.PrefixServingReplica)) {
				// Persistent replica: route only to the node that
				// holds the live, current-generation ready lease.
				rep, err := st.GetServingReplica(ctx, id)
				if err != nil {
					return nil, err
				}
				inst, err := st.GetPersistentInstance(ctx, rep.WorkspaceID, rep.InstanceID)
				if err != nil {
					return nil, err
				}
				live, err := st.ListServingNodes(ctx, time.Now())
				if err != nil {
					return nil, err
				}
				// Any ready replica of the current generation on a
				// live node boot is eligible — the pool has no single
				// active pointer; epochs only need to be allocated.
				current := rep.State == store.ServingReplicaReady &&
					rep.Epoch > 0 && rep.Epoch <= inst.LastEpoch &&
					rep.LeaseUntil.After(time.Now()) &&
					inst.Enabled && inst.Generation == rep.Generation &&
					inst.ReleaseID == rep.ReleaseID
				for _, n := range live {
					if n.NodeID == rep.NodeID && n.BootID == rep.BootID &&
						n.Incarnation == rep.NodeIncarnation && current {
						return &placement.Binding{
							InstanceID: rep.ID, NodeID: rep.NodeID, Epoch: rep.Epoch,
						}, nil
					}
				}
				return nil, placement.ErrNotBound
			}
			loc, err := st.LocateTenantResource(ctx, store.ResourceInstance, id)
			if err != nil {
				return nil, err
			}
			in, err := st.GetInstance(ctx, loc.WorkspaceID, id)
			if err != nil {
				return nil, err
			}
			if in.NodeID == "" {
				return nil, placement.ErrNotBound
			}
			return &placement.Binding{InstanceID: id, NodeID: in.NodeID, Epoch: in.LeaseEpoch}, nil
		})
	return client, client.HTTP.CloseIdleConnections, nil
}

func provideGlobalPolicies(cfg config.Config) (map[string]string, error) {
	// Global policies are read once here and travel with every create
	// request, so a node never depends on its own copy of --policy-dir.
	globalPolicies, err := policysvc.LoadDir(cfg.PolicyDir)
	if err != nil {
		return nil, fmt.Errorf("--policy-dir: %w", err)
	}

	return globalPolicies, nil
}

func provideSandboxOptions(ctx context.Context, cfg config.Config, st store.Store, rt runtime.Runtime, vaultSvc *vault.Service, rec sandbox.AuditSink, reg *capability.Registry, limits capability.ServerLimits, globalPolicies map[string]string, ac *access.Checker, repo *extensions.Repository) (sandbox.Options, error) {
	extOpts := repo.Options()
	return sandbox.Options{
		Store:               st,
		Runtime:             rt,
		Secrets:             vaultSvc,
		Audit:               rec,
		Registry:            reg,
		Ext:                 &extOpts,
		SpecPinner:          repo,
		Manifests:           repo,
		Limits:              limits,
		GlobalPolicies:      globalPolicies,
		Access:              ac,
		MaxInstancesPerUser: cfg.MaxInstancesPerUser,
		// Transaction-rebound boundaries: every store-backed
		// dependency is re-anchored on the tx so a reviewed publish
		// inside tx sees the tx snapshot and never the root store.
		Rebind: func(tx store.Store) (sandbox.BoundaryBindings, error) {
			txRepo := repo.WithStore(tx)
			txOpts := txRepo.Options()
			return sandbox.BoundaryBindings{
				Secrets:    vaultSvc.WithStore(tx),
				SpecPinner: txRepo,
				Manifests:  txRepo,
				Ext:        &txOpts,
			}, nil
		},
	}, nil
}

func provideAuth(cfg config.Config, st store.Store) (*auth.Service, func()) {
	svc := auth.NewService(st, cfg.CookieSecure)
	// The cleanup flushes buffered last_used_at writes before the
	// store closes (cleanups run in reverse provider order).
	return svc, svc.Close
}

func provideBasic(ctx context.Context, cfg config.Config, svc *auth.Service) (*auth.BasicLogin, error) {
	return auth.NewBasicLogin(ctx, svc, cfg.AdminUsername, cfg.AdminPassword)
}

func serverAddr(cfg config.Config) string {
	if cfg.Dev && !cfg.AddrExplicit {
		return "127.0.0.1:8080"
	}
	return cfg.Addr
}

func internalServerAddr(cfg config.Config) string {
	if cfg.InternalAddr == "" {
		if cfg.Dev && !cfg.DevAllowRemote {
			return "127.0.0.1:8081"
		}
		return ":8081"
	}
	if cfg.Dev && !cfg.DevAllowRemote && !cfg.InternalAddrExplicit {
		return "127.0.0.1:8081"
	}
	return cfg.InternalAddr
}

func provideAnonymous(ctx context.Context, cfg config.Config, st store.Store) (*store.User, error) {
	if !cfg.Dev {
		return nil, nil
	}
	if err := config.CheckDevAddr(serverAddr(cfg), cfg.DevAllowRemote); err != nil {
		return nil, err
	}
	slog.Warn("DEV MODE ENABLED — no login required; all API requests run as anonymous — do not use in production")
	anon, err := st.UpsertUserByEmail(ctx, "anonymous@localhost", "anonymous", "")
	if err != nil {
		return nil, fmt.Errorf("dev anonymous user: %w", err)
	}
	return anon, nil
}

func provideGoogle(ctx context.Context, cfg config.Config) (*auth.GoogleFlow, error) {
	flow, err := auth.InitGoogle(ctx, auth.GoogleConfig{
		ClientID:       cfg.GoogleClientID,
		ClientSecret:   cfg.GoogleClientSecret,
		ConsoleOrigin:  cfg.ConsoleOrigin,
		AllowedDomains: cfg.GoogleAllowedDomains,
	})
	if err != nil {
		return nil, fmt.Errorf("google oidc: %w", err)
	}
	return flow, nil
}

func provideWeb() fs.FS {
	if sub, err := fs.Sub(webpkg.Dist, "dist"); err == nil {
		return sub
	}
	return nil
}

// provideServingService is the API-side persistent control plane. It
// owns SQL; workers never touch the database.
func provideServingService(st store.Store, secrets sandbox.SecretResolver,
	globalPolicies map[string]string, sch *scheduler.Scheduler) (*serving.Service, error) {
	return serving.New(serving.Options{
		Store: st, Secrets: secrets, Scheduler: sch,
		GlobalPolicies: globalPolicies,
	})
}

func provideControlHandler(cfg config.Config, wk workerKey, st store.Store, sctl *serving.Service) http.Handler {
	return extensions.WithControlOptions(extensions.ControlOptions{
		Store:   st,
		Key:     []byte(wk),
		Control: sctl,
		AddrBoundary: placement.AddrBoundary{
			AllowedCIDRs:       cfg.WorkerAllowCIDRs,
			AllowedDNSSuffixes: cfg.WorkerAllowDNSSuffixes,
		},
	})
}

func provideReadyState(st store.Store, objStore cloud.ObjectStore, rec *audit.Recorder) *ReadyState {
	m := observability.DefaultMetrics
	if ps, ok := st.(interface{ PoolStats() (sql.DBStats, bool) }); ok {
		m.RegisterGauge("calcside_db_pool_open_connections", "Open SQL database connections.", func() float64 {
			if s, ok := ps.PoolStats(); ok {
				return float64(s.OpenConnections)
			}
			return 0
		})
		m.RegisterGauge("calcside_db_pool_in_use_connections", "In-use SQL database connections.", func() float64 {
			if s, ok := ps.PoolStats(); ok {
				return float64(s.InUse)
			}
			return 0
		})
		m.RegisterGauge("calcside_db_pool_idle_connections", "Idle SQL database connections.", func() float64 {
			if s, ok := ps.PoolStats(); ok {
				return float64(s.Idle)
			}
			return 0
		})
		m.RegisterGauge("calcside_db_pool_wait_count_total", "Total SQL pool waits.", func() float64 {
			if s, ok := ps.PoolStats(); ok {
				return float64(s.WaitCount)
			}
			return 0
		})
	}
	if rec != nil {
		m.RegisterGauge("calcside_audit_queue_depth", "Audit events queued for persistence.", func() float64 {
			return float64(rec.QueueDepth())
		})
		m.RegisterGauge("calcside_audit_dropped_total", "Audit events dropped due to overflow or invalid metadata.", func() float64 {
			return float64(rec.Dropped())
		})
	}
	if st != nil {
		m.RegisterGauge("calcside_worker_nodes_live", "Currently live registered worker nodes.", func() float64 {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			nodes, err := st.ListServingNodes(ctx, time.Now().UTC())
			if err != nil {
				return 0
			}
			return float64(len(nodes))
		})
	}
	return &ReadyState{st: st, objStore: objStore}
}

func serverWriteTimeout(cfg config.Config) time.Duration {
	wt := cfg.MaxExecTimeout + 30*time.Second
	if wt < 2*time.Minute {
		wt = 2 * time.Minute
	}
	return wt
}

func provideInternalServer(cfg config.Config, controlHandler http.Handler, ready *ReadyState) *InternalServer {
	mux := http.NewServeMux()
	mux.Handle("/internal/v1/", controlHandler)
	mux.Handle("/metrics", observability.DefaultMetrics.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		rctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := ready.Check(rctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return &InternalServer{Server: &http.Server{
		Addr:              internalServerAddr(cfg),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      serverWriteTimeout(cfg),
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}}
}

func provideServer(cfg config.Config, deps api.Deps, flow *auth.GoogleFlow, controlHandler http.Handler, ready *ReadyState) *http.Server {
	deps.Dev = cfg.Dev
	deps.GoogleEnabled = flow != nil
	deps.TrustedProxies = cfg.TrustedProxyCIDRs
	deps.ReadyCheck = ready.Check
	deps.RateLimits = &api.RateLimitSet{
		InstanceCreate: guardrails.NewRateLimiter(cfg.RateLimitCreatePerMin, time.Minute),
		Execution:      guardrails.NewRateLimiter(cfg.RateLimitExecPerMin, time.Minute),
		PolicyValidate: guardrails.NewRateLimiter(cfg.RateLimitPolicyPerMin, time.Minute),
		MCP:            guardrails.NewRateLimiter(cfg.RateLimitMCPPerMin, time.Minute),
	}
	svc := deps.Auth
	mux := api.Handler(deps)
	mux2 := http.NewServeMux()
	if cfg.DualMountInternal {
		slog.Warn("DUAL-MOUNTING /internal/v1 on client-facing listener — disable after rolling worker upgrade")
		mux2.Handle("/internal/v1/", controlHandler)
	} else {
		mux2.Handle("/internal/", http.NotFoundHandler())
	}
	// /metrics is internal-only on :8081 and must never be served on :8080.
	mux2.Handle("/metrics", http.NotFoundHandler())
	mux2.Handle("/", mux)
	mux = mux2
	if flow != nil {
		flow.Bind(svc)
		mux2 := http.NewServeMux()
		mux2.Handle("/auth/google/login", flow.LoginHandler())
		mux2.Handle("/auth/google/callback", flow.CallbackHandler())
		mux2.Handle("/", mux)
		mux = mux2
	} else {
		slog.Info("google login disabled (no --google-client-id)")
	}

	if deps.Previews != nil {
		mux = deps.Previews.Wrap(mux)
	}
	return &http.Server{
		Addr:              serverAddr(cfg),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      serverWriteTimeout(cfg),
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

func provideArtifacts(cfg config.Config, sbx *sandbox.Service, objStore cloud.ObjectStore) (*api.ArtifactPreviews, func(), error) {
	previews, err := api.NewArtifactPreviews(artifact.Config{BaseURL: cfg.ArtifactPreviewBaseURL, ConsoleOrigin: cfg.ConsoleOrigin, AllowScripts: cfg.ArtifactAllowScripts, AllowLocalHTTP: cfg.Dev}, sbx, objStore)
	if err != nil {
		return nil, nil, err
	}
	return previews, previews.Close, nil
}

// provideRenderClient builds the MCP chart-image renderer client
// (EP-0024). The return type is the interface so an unconfigured
// renderer is a true nil — a typed-nil *render.Client would defeat the
// mcp layer's nil check.
func provideRenderClient(cfg config.Config) mcpapi.Renderer {
	if cfg.RenderURL == "" {
		return nil
	}
	return render.New(cfg.RenderURL, cfg.RenderKey)
}

func provideExtCatalog(repo *extensions.Repository) capext.CatalogProvider {
	return extensions.NewCatalog(repo)
}

// provideApplicationService wires the durable named-function service:
// drafts + publish/test/invoke against the shared runtime and access
// checker. The instance quota doubles as the application quota until a
// dedicated flag exists.
func provideApplicationService(st store.Store, rt runtime.Runtime, sb *sandbox.Service,
	ac *access.Checker, rec appsvc.AuditSink, cfg config.Config, rs *runsvc.Service) (*appsvc.Service, error) {
	return appsvc.New(appsvc.Options{
		Store: st, Runtime: rt, Sandbox: sb, Access: ac, Audit: rec, Runs: rs,
		MaxPerUser: cfg.MaxInstancesPerUser,
	})
}

// provideModuleService wires the workspace module library service:
// drafts, source validation, publish preview/publish, history.
func provideModuleService(st store.Store, ac *access.Checker, reg *capability.Registry,
	repo *extensions.Repository, sb *sandbox.Service) (*modsvc.Service, error) {
	return modsvc.New(modsvc.Options{
		Store: st, Access: ac, Registry: reg, SpecPinner: repo, Sandbox: sb,
	})
}

// provideRunService wires the durable-run lifecycle: Begin/Complete for
// Test/Invoke plus the background dispatch loop started by serve.
func provideRunService(st store.Store, rt runtime.Runtime, sb *sandbox.Service,
	ac *access.Checker, rec runsvc.AuditSink, c *vaultcipher.Cipher, cfg config.Config) (*runsvc.Service, error) {
	return runsvc.New(runsvc.Options{
		Store: st, Runtime: rt, Sandbox: sb, Access: ac, Audit: rec,
		Cipher: c, ConsoleOrigin: cfg.ConsoleOrigin,
	})
}
