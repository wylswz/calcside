package main

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/api"
	"calcside/cmd/calcside/internal/artifact"
	"calcside/cmd/calcside/internal/audit"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/config"
	"calcside/cmd/calcside/internal/extensions"
	_ "calcside/cmd/calcside/internal/gormstore"
	mcpapi "calcside/cmd/calcside/internal/mcp"
	"calcside/cmd/calcside/internal/render"
	"calcside/cmd/calcside/internal/scheduler"
	"calcside/cmd/calcside/internal/service/access"
	appsvc "calcside/cmd/calcside/internal/service/application"
	connectionsvc "calcside/cmd/calcside/internal/service/connection"
	modsvc "calcside/cmd/calcside/internal/service/module"
	policysvc "calcside/cmd/calcside/internal/service/policy"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/cmd/calcside/internal/service/serving"
	"calcside/cmd/calcside/internal/service/vault"
	"calcside/cmd/calcside/internal/vaultcipher"
	"calcside/internal/authz"
	"calcside/internal/capability"
	capext "calcside/internal/capability/ext"
	capfs "calcside/internal/capability/fs"
	capio "calcside/internal/capability/io"
	capnet "calcside/internal/capability/net"
	"calcside/internal/placement"
	"calcside/internal/runtime"
	"calcside/internal/runtime/worker"
	"calcside/internal/store"
	webpkg "calcside/webdist"
)

type application struct {
	Server  *http.Server
	Sandbox *sandbox.Service
	// Serving is the persistent-instance scheduler.
	Serving *serving.Service
	// Runs is the EP-0016 durable-run dispatcher.
	Runs *runsvc.Service
}

func provideStore(ctx context.Context, cfg config.Config) (store.Store, func(), error) {
	st, err := store.Open(ctx, cfg.Store, cfg.DSN)
	if err != nil {
		return nil, nil, fmt.Errorf("open store: %w", err)
	}
	return st, func() { _ = st.Close() }, nil
}

func provideAccessChecker(ctx context.Context, cfg config.Config, st store.Store) (*access.Checker, func(), error) {
	var eng authz.Engine
	switch cfg.Authz.Engine {
	case "spicedb":
		sdb, err := authz.NewSpiceDBEngine(ctx, cfg.Authz)
		if err != nil {
			return nil, nil, fmt.Errorf("init spicedb authz engine: %w", err)
		}
		slog.Info("authorization engine enabled", "engine", "spicedb", "endpoint", cfg.Authz.SpiceDBEndpoint)
		eng = sdb
	default:
		eng = authz.NewLocalEngine(st)
	}
	return access.NewWithEngine(st, eng), func() { _ = eng.Close() }, nil
}

func provideRecorder(st store.Store) (*audit.Recorder, func()) {
	rec := audit.NewRecorder(st)
	return rec, rec.Close
}

func provideCipher(cfg config.Config) (*vaultcipher.Cipher, error) {
	if cfg.SecretKey == "" {
		slog.Warn("secrets vault disabled (no --secret-key)")
		return nil, nil
	}
	cipher, err := vaultcipher.NewCipher(cfg.SecretKey)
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

func provideRuntime(cfg config.Config, st store.Store, sch *scheduler.Scheduler) (runtime.Runtime, func(), error) {
	// The API tier never executes code — every call forwards to a
	// remote worker node; --worker-key is required and workers
	// self-register their endpoints. Node membership always comes from
	// the scheduler so a new worker is eligible without any API
	// config reload.
	if cfg.WorkerKey == "" {
		return nil, nil, fmt.Errorf("--worker-key is required")
	}
	client := worker.NewClient(
		[]byte(cfg.WorkerKey),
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
			in, err := st.GetInstance(ctx, id)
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

func provideSandboxOptions(ctx context.Context, cfg config.Config, st store.Store, rt runtime.Runtime, vaultSvc *vault.Service, connSvc *connectionsvc.Service, rec sandbox.AuditSink, reg *capability.Registry, limits capability.ServerLimits, globalPolicies map[string]string, ac *access.Checker, repo *extensions.Repository) (sandbox.Options, error) {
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
		Connections:         connSvc,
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
				Secrets:     vaultSvc.WithStore(tx),
				SpecPinner:  txRepo,
				Manifests:   txRepo,
				Connections: connSvc.WithStore(tx, txRepo),
				Ext:         &txOpts,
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
func provideServingService(st store.Store, secrets sandbox.SecretResolver, connSvc *connectionsvc.Service,
	globalPolicies map[string]string, sch *scheduler.Scheduler) (*serving.Service, error) {
	return serving.New(serving.Options{
		Store: st, Secrets: secrets, Connections: connSvc, Scheduler: sch,
		GlobalPolicies: globalPolicies,
	})
}

func provideServer(cfg config.Config, st store.Store, deps api.Deps, flow *auth.GoogleFlow, sctl *serving.Service) *http.Server {
	deps.Dev = cfg.Dev
	deps.GoogleEnabled = flow != nil
	svc := deps.Auth
	mux := api.Handler(deps)
	// The api-callback surface (ext tree + node control) is signed
	// with the same shared key as the runtime protocol — always
	// mounted because workers self-register through it.
	mux2 := http.NewServeMux()
	mux2.Handle("/internal/v1/", extensions.WithControl(st, []byte(cfg.WorkerKey), sctl))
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
	return &http.Server{Addr: serverAddr(cfg), Handler: mux}
}

func provideArtifacts(cfg config.Config, sbx *sandbox.Service) (*api.ArtifactPreviews, func(), error) {
	previews, err := api.NewArtifactPreviews(artifact.Config{BaseURL: cfg.ArtifactPreviewBaseURL, ConsoleOrigin: cfg.ConsoleOrigin, AllowScripts: cfg.ArtifactAllowScripts, AllowLocalHTTP: cfg.Dev}, sbx)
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
