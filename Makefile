SHELL := /bin/bash

BINARIES := bin/calcside bin/calcside-worker
# The Go module lives in server/; every go command runs there via -C.
WIRE_PACKAGES := ./internal/node ./cmd/calcside ./cmd/calcside-worker

.PHONY: build test test-cgroup test-cgroup-host lint web dev serve-dev tidy gen gen-check wire wire-check migrate-new migrate-hash migrate-validate migrate-apply migrate-status test-postgres sdk-test sdk-lint docker-env benchmark benchmark-smoke helm-lint render-test e2e quint-check quint-mbt gcp-e2e

# First-run compose setup: generate docker/.env from .env.example
# with random secrets, or copy docker/.env.example to fill in yourself.
docker-env:
	@docker/init-env.sh

build: web $(BINARIES)

$(BINARIES): $(shell find server/cmd server/internal -name '*.go') server/webdist/dist/index.html
	go -C server build -o $(CURDIR)/bin/calcside ./cmd/calcside
	go -C server build -o $(CURDIR)/bin/calcside-worker ./cmd/calcside-worker

# go:embed packages the console; keep the binary in sync with web builds.
server/webdist/dist/index.html: web
	@true

web:
	pnpm -C web install --frozen-lockfile
	pnpm -C web build

test:
	go -C server test -race ./...

# Cucumber acceptance tests: builds the API/worker, applies SQLite
# migrations and boots a disposable dev stack (needs atlas on PATH).
e2e:
	pnpm -C web test:e2e

benchmark:
	k6 run --no-usage-report benchmark/api.js

benchmark-smoke:
	@for scenario in exec lifecycle read; do \
	  BENCH_SCENARIO=$$scenario BENCH_VUS=1 BENCH_ITERATIONS=1 \
	    k6 run --no-usage-report benchmark/api.js || exit $$?; \
	done

# Per-instance cgroup memory limit test (Linux, root). Runs the test binary
# in a throwaway privileged container; the container's processes move to
# /init first, since cgroup v2 only delegates controllers from a group
# that has no member processes. The supervisor never writes above its
# parent group, so memory is enabled at the root here.
test-cgroup:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version -f '{{.Server.Arch}}') \
	  go -C server test -c -o $(CURDIR)/bin/subproc.linux.test ./internal/runtime/subproc
	docker run --rm --privileged --cgroupns=private -v $(CURDIR)/bin:/t:ro \
	  --entrypoint sh alpine:3.22 -c '\
	    mkdir /sys/fs/cgroup/init && \
	    for p in $$(cat /sys/fs/cgroup/cgroup.procs); do echo $$p > /sys/fs/cgroup/init/cgroup.procs 2>/dev/null; done; \
	    echo +memory > /sys/fs/cgroup/cgroup.subtree_control && \
	    for ctrl in cpu pids; do grep -qw $$ctrl /sys/fs/cgroup/cgroup.controllers && echo "+$$ctrl" > /sys/fs/cgroup/cgroup.subtree_control 2>/dev/null || true; done; \
	    CALCSIDE_TEST_CGROUP=1 CALCSIDE_TEST_CGROUP_PARENT=/calcside-test \
	      exec /t/subproc.linux.test -test.v -test.run Cgroup'

# Same test straight on a Linux host via sudo, with -race. The parent sits
# under the real root cgroup, which is exempt from that constraint
# (systemd normally enables memory there already).
test-cgroup-host:
	go -C server test -race -c -o $(CURDIR)/bin/subproc.test ./internal/runtime/subproc
	sudo sh -c 'echo +memory > /sys/fs/cgroup/cgroup.subtree_control'
	sudo env CALCSIDE_TEST_CGROUP=1 CALCSIDE_TEST_CGROUP_PARENT=/calcside-test \
	  bin/subproc.test -test.v -test.run Cgroup

lint: gen-check
	go -C server vet ./...
	@test -z "$$(cd server && gofmt -l .)" || (cd server && gofmt -l . && exit 1)
	pnpm -C web typecheck
	pnpm -C web lint

# Helm chart checks (requires the helm CLI). Not part of `lint` so Go/web
# checks stay usable without Helm installed.
helm-lint:
	helm lint charts/calcside
	helm template calcside charts/calcside --namespace calcside >/dev/null
	helm template calcside charts/calcside --namespace calcside \
	  --set ingress.enabled=true --set ingress.host=calcside.example.com >/dev/null
	helm template calcside charts/calcside --namespace calcside \
	  --set database.driver=postgres \
	  --set-string database.postgres.dsn='postgres://user:pass@postgres:5432/calcside?sslmode=disable&search_path=public' \
	  --set replicaCount=2 >/dev/null
	! helm template calcside charts/calcside --namespace calcside \
	  --set worker.enabled=false 2>/dev/null
	! helm template calcside charts/calcside --namespace calcside \
	  --set worker.replicaCount=0 2>/dev/null
	# Renderer: enabled by default — the chart must emit the render
	# Deployment + NetworkPolicy; disabled must emit neither, and no
	# CALCSIDE_RENDER_* env vars may leak into the API.
	helm template calcside charts/calcside --namespace calcside --set render.enabled=false >/dev/null
	@out=$$(helm template calcside charts/calcside --namespace calcside); \
	  echo "$$out" | grep -q "name: calcside-render" && \
	  echo "$$out" | grep -q "kind: NetworkPolicy" && \
	  echo "$$out" | grep -q "CALCSIDE_RENDER_URL" || \
	    { echo "helm-lint: enabled render missing render Deployment/NetworkPolicy/env" >&2; exit 1; }; \
	  dis=$$(helm template calcside charts/calcside --namespace calcside --set render.enabled=false); \
	  echo "$$dis" | grep -q "calcside-render" && \
	    { echo "helm-lint: disabled render still emits render resources" >&2; exit 1; }; \
	  echo "$$dis" | grep -q "CALCSIDE_RENDER" && \
	    { echo "helm-lint: disabled render leaks CALCSIDE_RENDER_* env" >&2; exit 1; }; \
	  echo "helm-lint: render on/off ok"
	# Worker self-registration: scaling worker.replicaCount must not
	# change the pod template (the checksum omits replicaCount) and the
	# API carries no static worker list — it only holds the shared key.
	# -s scopes the render so chart-generated Secrets can't diff.
	@w1=$$(helm template calcside charts/calcside --namespace calcside -s templates/worker-statefulset.yaml --set worker.replicaCount=1); \
	  w3=$$(helm template calcside charts/calcside --namespace calcside -s templates/worker-statefulset.yaml --set worker.replicaCount=3); \
	  d1=$$(printf '%s\n' "$$w1" | grep -v 'replicas:'); \
	  d3=$$(printf '%s\n' "$$w3" | grep -v 'replicas:'); \
	  [ "$$d1" = "$$d3" ] || \
	    { echo "helm-lint: worker.replicaCount changed pod templates" >&2; exit 1; }; \
	  a1=$$(helm template calcside charts/calcside --namespace calcside -s templates/api-deployment.yaml --set worker.replicaCount=1); \
	  a3=$$(helm template calcside charts/calcside --namespace calcside -s templates/api-deployment.yaml --set worker.replicaCount=3); \
	  [ "$$a1" = "$$a3" ] || \
	    { echo "helm-lint: worker.replicaCount changed the API deployment" >&2; exit 1; }; \
	  api=$$(helm template calcside charts/calcside --namespace calcside -s templates/api-deployment.yaml); \
	  printf '%s\n' "$$api" | grep -q 'CALCSIDE_WORKERS' && \
	    { echo "helm-lint: static CALCSIDE_WORKERS still rendered" >&2; exit 1; }; \
	  printf '%s\n' "$$api" | grep -q 'CALCSIDE_WORKER_DISCOVERY' && \
	    { echo "helm-lint: CALCSIDE_WORKER_DISCOVERY still rendered" >&2; exit 1; }; \
	  printf '%s\n' "$$w1" | grep -q 'CALCSIDE_WORKER_ADVERTISE_ADDR' && \
	  printf '%s\n' "$$w1" | grep -q 'status.podIP' && \
	  printf '%s\n' "$$w1" | grep -q 'calcside-internal:8081' && \
	  printf '%s\n' "$$w1" | grep -q '/readyz' || \
	    { echo "helm-lint: worker registration env or /readyz probe missing" >&2; exit 1; }; \
	  echo "helm-lint: worker registration ok"
	@# Enterprise Kubernetes topology invariants:
	@# 1. Multi-replica PG API uses RollingUpdate, no RWO PVC, no migrate initContainer.
	@# 2. Release-scoped migration Job exists; distinct API/worker/render ServiceAccounts exist.
	@# 3. Internal Service exposes 8081 only; Worker NetworkPolicy blocks metadata 169.254.0.0/16.
	@set -eu; \
	  pg=$$(helm template calcside charts/calcside --namespace calcside \
	    --set database.driver=postgres \
	    --set-string database.postgres.dsn='postgres://user:pass@postgres:5432/calcside?sslmode=disable&search_path=public' \
	    --set replicaCount=2 \
	    --set 'serviceAccount.annotations.iam\.gke\.io/gcp-service-account=api@proj.iam.gserviceaccount.com' \
	    --set 'worker.serviceAccount.annotations.iam\.gke\.io/gcp-service-account=worker@proj.iam.gserviceaccount.com'); \
	  pg_api=$$(helm template calcside charts/calcside --namespace calcside -s templates/api-deployment.yaml \
	    --set database.driver=postgres \
	    --set-string database.postgres.dsn='postgres://user:pass@postgres:5432/calcside?sslmode=disable&search_path=public' \
	    --set replicaCount=2); \
	  printf '%s\n' "$$pg_api" | grep -q 'type: RollingUpdate' || { echo "helm-lint: API not RollingUpdate" >&2; exit 1; }; \
	  printf '%s\n' "$$pg_api" | grep -q 'initContainers:' && { echo "helm-lint: API pod still has migration initContainer" >&2; exit 1; }; \
	  printf '%s\n' "$$pg" | grep -q 'kind: PersistentVolumeClaim' && { echo "helm-lint: unexpected default PVC rendered" >&2; exit 1; }; \
	  printf '%s\n' "$$pg" | grep -q 'kind: Job' || { echo "helm-lint: release migration Job missing" >&2; exit 1; }; \
	  printf '%s\n' "$$pg" | grep -q 'name: calcside-internal' || { echo "helm-lint: internal Service missing" >&2; exit 1; }; \
	  printf '%s\n' "$$pg" | grep -q '169.254.0.0/16' || { echo "helm-lint: worker NetworkPolicy metadata block missing" >&2; exit 1; }; \
	  printf '%s\n' "$$pg" | grep -q 'name: calcside-worker' || { echo "helm-lint: worker ServiceAccount missing" >&2; exit 1; }; \
	  printf '%s\n' "$$pg" | grep -q 'api@proj.iam.gserviceaccount.com' && \
	  printf '%s\n' "$$pg" | grep -q 'worker@proj.iam.gserviceaccount.com' || { echo "helm-lint: distinct Workload Identity SAs missing" >&2; exit 1; }; \
	  echo "helm-lint: enterprise k8s topology ok"

# calcside-render unit tests (Node built-in runner).
render-test:
	pnpm -C render install --frozen-lockfile
	pnpm -C render test

wire:
	go -C server tool wire $(WIRE_PACKAGES)

wire-check:
	go -C server tool wire diff $(WIRE_PACKAGES)

# Generated code (api/openapi.yaml and api/worker.openapi.yaml are the
# source of truth — edit them, never the generated files).
gen:
	go -C server generate ./...
	pnpm -C web gen

gen-check: wire-check
	$(MAKE) gen
	git diff --exit-code -- server/cmd/calcside/internal/api/gen server/cmd/calcside/internal/api/intgen server/internal/runtime/remote/gen server/cmd/calcside-worker/internal/apiclient web/src/api/schema.ts server/cmd/calcside/wire_gen.go server/cmd/calcside-worker/wire_gen.go server/internal/node/wire_gen.go

# Store schema migrations (Atlas, see server/atlas.hcl): hand-written SQL,
# one dir per dialect, same version in each. Requires the atlas CLI.
# Atlas runs from server/, where atlas.hcl and the migration dirs live.
MIGRATIONS := server/cmd/calcside/internal/gormstore/migrations
MIGRATION_DIALECTS := sqlite postgres

MIGRATION_ENV ?= sqlite
export name

migrate-new:
	@set -eu; [[ "$${name}" =~ ^[a-zA-Z0-9_]+$$ ]] || { echo "usage: make migrate-new name=<letters_digits_underscores>" >&2; exit 1; }; \
	v=$$(date -u +%Y%m%d%H%M%S); \
	for d in $(MIGRATION_DIALECTS); do test ! -e "$(MIGRATIONS)/$$d/$${v}_$${name}.sql"; done; \
	for d in $(MIGRATION_DIALECTS); do \
	  f="$(MIGRATIONS)/$$d/$${v}_$${name}.sql"; (set -C; : > "$$f"); echo "created $$f"; \
	done
	$(MAKE) migrate-hash

migrate-hash:
	@for d in $(MIGRATION_DIALECTS); do (cd server && atlas migrate hash --dir file://cmd/calcside/internal/gormstore/migrations/$$d) || exit 1; done

migrate-validate:
	@for d in $(MIGRATION_DIALECTS); do (cd server && atlas migrate validate --env $$d) || exit 1; echo "$$d: ok"; done

migrate-apply:
	@test -n "$$ATLAS_DB_URL" || { echo "set ATLAS_DB_URL first" >&2; exit 1; }
	cd server && atlas migrate apply --env $(MIGRATION_ENV)

migrate-status:
	@test -n "$$ATLAS_DB_URL" || { echo "set ATLAS_DB_URL first" >&2; exit 1; }
	cd server && atlas migrate status --env $(MIGRATION_ENV)

# gormstore tests (storetest conformance + migrations) against a
# throwaway PostgreSQL in Docker; plain `go test` skips postgres.
TEST_PG_PORT ?= 55432
test-postgres:
	@set -eu; \
	cid=$$(docker run -d --rm -p 127.0.0.1:$(TEST_PG_PORT):5432 -e POSTGRES_PASSWORD=postgres postgres:17-alpine); \
	trap 'docker stop "$$cid" >/dev/null' EXIT; \
	ready=0; for i in $$(seq 1 60); do \
	  if docker exec "$$cid" pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1; then ready=1; break; fi; sleep 1; \
	done; test $$ready -eq 1; \
	CALCSIDE_TEST_POSTGRES_DSN="postgres://postgres:postgres@127.0.0.1:$(TEST_PG_PORT)/postgres?sslmode=disable" \
	  go -C server test -race -count=1 ./internal/store/... ./cmd/calcside/internal/gormstore/...

# DEV ONLY — fixed throwaway key so `make dev` enables the secrets vault.
CALCSIDE_SECRET_KEY ?= MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=

DEV_API_PORT ?= 8787
DEV_INTERNAL_PORT ?= 8788
DEV_WORKER_PORT ?= 8090
DEV_WORKER_ID ?= dev-w1
# DEV ONLY — fixed throwaway key for the API↔worker shared secret.
DEV_WORKER_KEY ?= dev-worker-key-not-secret
DEV_RENDER_PORT ?= 8091
# DEV ONLY — fixed throwaway key for the API→render shared secret.
DEV_RENDER_KEY ?= dev-render-key-not-secret
DEV_DSN ?= calcside-dev.db
DEV_EXT_ROOTS ?= $(CURDIR)/contrib
DEV_NET_ALLOW_CIDRS ?= 198.18.0.0/15
export VITE_API_TARGET ?= http://127.0.0.1:$(DEV_API_PORT)

# One command: worker + API (--dev, anonymous, remote exec tier) + Vite
# frontend. Ctrl-C kills all three. Binaries are prebuilt (fail fast on
# compile errors); the API starts once the worker is healthy and Vite
# once the API is, so nothing proxy-serves ECONNREFUSED.
dev:
	@cd server && ATLAS_DB_URL="sqlite://$(abspath $(DEV_DSN))" atlas migrate apply --env sqlite
	@go -C server build -o $(CURDIR)/bin/calcside-dev ./cmd/calcside
	@go -C server build -o $(CURDIR)/bin/calcside-worker-dev ./cmd/calcside-worker
	@if [ ! -d render/node_modules ]; then pnpm -C render install --frozen-lockfile; fi
	@trap 'kill 0' INT TERM EXIT; \
	( RENDER_ADDR=127.0.0.1:$(DEV_RENDER_PORT) CALCSIDE_RENDER_KEY=$(DEV_RENDER_KEY) \
	    exec node render/src/server.js ) & \
	render_pid=$$!; \
	healthy=0; \
	for i in $$(seq 1 240); do \
	  if ! kill -0 $$render_pid 2>/dev/null; then \
	    echo "make dev: render exited before becoming healthy" >&2; exit 1; \
	  fi; \
	  if curl -sf http://127.0.0.1:$(DEV_RENDER_PORT)/healthz >/dev/null 2>&1; then \
	    healthy=1; break; \
	  fi; \
	  sleep 0.25; \
	done; \
	if [ $$healthy -ne 1 ]; then \
	  echo "make dev: render did not answer /healthz within 60s" >&2; exit 1; \
	fi; \
	( bin/calcside-worker-dev serve --listen 127.0.0.1:$(DEV_WORKER_PORT) \
	    --node-id $(DEV_WORKER_ID) --shared-key $(DEV_WORKER_KEY) \
	    --api-addr http://127.0.0.1:$(DEV_INTERNAL_PORT) \
	    --advertise-addr 127.0.0.1:$(DEV_WORKER_PORT) \
	    --net-allow-cidrs=$(DEV_NET_ALLOW_CIDRS) ) & \
	worker_pid=$$!; \
	healthy=0; \
	for i in $$(seq 1 240); do \
	  if ! kill -0 $$worker_pid 2>/dev/null; then \
	    echo "make dev: worker exited before becoming healthy" >&2; exit 1; \
	  fi; \
	  if curl -sf http://127.0.0.1:$(DEV_WORKER_PORT)/healthz >/dev/null 2>&1; then \
	    healthy=1; break; \
	  fi; \
	  sleep 0.25; \
	done; \
	if [ $$healthy -ne 1 ]; then \
	  echo "make dev: worker did not answer /healthz within 60s" >&2; exit 1; \
	fi; \
	( bin/calcside-dev serve --dev --addr 127.0.0.1:$(DEV_API_PORT) \
	    --internal-addr 127.0.0.1:$(DEV_INTERNAL_PORT) \
	    --console-origin="$${CALCSIDE_CONSOLE_ORIGIN:-http://localhost:5173}" \
	    --policy-dir server/policies/examples --secret-key $(CALCSIDE_SECRET_KEY) \
	    --dsn $(DEV_DSN) --ext-local-roots $(DEV_EXT_ROOTS) \
	    --net-allow-cidrs=$(DEV_NET_ALLOW_CIDRS) \
	    --worker-key $(DEV_WORKER_KEY) \
	    --render-url http://127.0.0.1:$(DEV_RENDER_PORT) \
	    --render-key $(DEV_RENDER_KEY) ) & \
	backend_pid=$$!; \
	healthy=0; \
	for i in $$(seq 1 240); do \
	  if ! kill -0 $$backend_pid 2>/dev/null; then \
	    echo "make dev: backend exited before becoming healthy" >&2; exit 1; \
	  fi; \
	  if curl -sf http://127.0.0.1:$(DEV_API_PORT)/healthz >/dev/null 2>&1; then \
	    healthy=1; break; \
	  fi; \
	  sleep 0.25; \
	done; \
	if [ $$healthy -ne 1 ]; then \
	  echo "make dev: backend did not answer /healthz within 60s" >&2; exit 1; \
	fi; \
	ready=0; \
	for i in $$(seq 1 240); do \
	  if ! kill -0 $$worker_pid 2>/dev/null; then \
	    echo "make dev: worker exited before registering" >&2; exit 1; \
	  fi; \
	  if curl -sf http://127.0.0.1:$(DEV_WORKER_PORT)/readyz >/dev/null 2>&1; then \
	    ready=1; break; \
	  fi; \
	  sleep 0.25; \
	done; \
	if [ $$ready -ne 1 ]; then \
	  echo "make dev: worker did not register with the API within 60s" >&2; exit 1; \
	fi; \
	( if [ ! -d web/node_modules ]; then pnpm -C web install --frozen-lockfile; fi; \
	  pnpm -C web dev ) & \
	wait

# Backend only, serving the embedded console (run `make web` first).
serve-dev:
	@cd server && ATLAS_DB_URL="sqlite://$(abspath $(DEV_DSN))" atlas migrate apply --env sqlite
	@go -C server build -o $(CURDIR)/bin/calcside-dev ./cmd/calcside
	@go -C server build -o $(CURDIR)/bin/calcside-worker-dev ./cmd/calcside-worker
	@if [ ! -d render/node_modules ]; then pnpm -C render install --frozen-lockfile; fi
	@api_pid=""; worker_pid=""; render_pid=""; \
	cleanup() { [ -n "$$api_pid" ] && kill "$$api_pid" 2>/dev/null || true; [ -n "$$worker_pid" ] && kill "$$worker_pid" 2>/dev/null || true; [ -n "$$render_pid" ] && kill "$$render_pid" 2>/dev/null || true; }; \
	trap cleanup INT TERM EXIT; \
	( RENDER_ADDR=127.0.0.1:$(DEV_RENDER_PORT) CALCSIDE_RENDER_KEY=$(DEV_RENDER_KEY) \
	    exec node render/src/server.js ) & \
	render_pid=$$!; \
	healthy=0; \
	for i in $$(seq 1 240); do \
	  if ! kill -0 $$render_pid 2>/dev/null; then \
	    echo "make serve-dev: render exited before becoming healthy" >&2; exit 1; \
	  fi; \
	  if curl -sf http://127.0.0.1:$(DEV_RENDER_PORT)/healthz >/dev/null 2>&1; then \
	    healthy=1; break; \
	  fi; \
	  sleep 0.25; \
	done; \
	if [ $$healthy -ne 1 ]; then \
	  echo "make serve-dev: render did not answer /healthz within 60s" >&2; exit 1; \
	fi; \
	( bin/calcside-worker-dev serve --listen 127.0.0.1:$(DEV_WORKER_PORT) \
	    --node-id $(DEV_WORKER_ID) --shared-key $(DEV_WORKER_KEY) \
	    --api-addr http://127.0.0.1:$(DEV_INTERNAL_PORT) \
	    --advertise-addr 127.0.0.1:$(DEV_WORKER_PORT) \
	    --net-allow-cidrs=$(DEV_NET_ALLOW_CIDRS) ) & \
	worker_pid=$$!; \
	healthy=0; \
	for i in $$(seq 1 240); do \
	  if ! kill -0 $$worker_pid 2>/dev/null; then \
	    echo "make serve-dev: worker exited before becoming healthy" >&2; exit 1; \
	  fi; \
	  if curl -sf http://127.0.0.1:$(DEV_WORKER_PORT)/healthz >/dev/null 2>&1; then \
	    healthy=1; break; \
	  fi; \
	  sleep 0.25; \
	done; \
	if [ $$healthy -ne 1 ]; then \
	  echo "make serve-dev: worker did not answer /healthz within 60s" >&2; exit 1; \
	fi; \
	bin/calcside-dev serve --dev --addr 127.0.0.1:$(DEV_API_PORT) \
	  --internal-addr 127.0.0.1:$(DEV_INTERNAL_PORT) \
	  --console-origin="$${CALCSIDE_CONSOLE_ORIGIN:-http://localhost:$(DEV_API_PORT)}" \
	  --policy-dir server/policies/examples --secret-key $(CALCSIDE_SECRET_KEY) \
	  --dsn $(DEV_DSN) --ext-local-roots $(DEV_EXT_ROOTS) \
	  --net-allow-cidrs=$(DEV_NET_ALLOW_CIDRS) \
	  --worker-key $(DEV_WORKER_KEY) \
	  --render-url http://127.0.0.1:$(DEV_RENDER_PORT) \
	  --render-key $(DEV_RENDER_KEY) & \
	api_pid=$$!; \
	ready=0; \
	for i in $$(seq 1 240); do \
	  if ! kill -0 $$api_pid 2>/dev/null; then \
	    echo "make serve-dev: backend exited before the worker registered" >&2; exit 1; \
	  fi; \
	  if curl -sf http://127.0.0.1:$(DEV_WORKER_PORT)/readyz >/dev/null 2>&1; then \
	    ready=1; break; \
	  fi; \
	  sleep 0.25; \
	done; \
	if [ $$ready -ne 1 ]; then \
	  echo "make serve-dev: worker did not register with the API within 60s" >&2; exit 1; \
	fi; \
	wait $$api_pid

tidy:
	go -C server mod tidy

# Python SDK (sdk/python): uv project. UV_PROJECT_ENVIRONMENT pins the
# project venv in case a foreign one is activated.
sdk-test:
	cd sdk/python && UV_PROJECT_ENVIRONMENT=$(CURDIR)/sdk/python/.venv \
	  uv run --extra langchain pytest -q

sdk-lint:
	cd sdk/python && UV_PROJECT_ENVIRONMENT=$(CURDIR)/sdk/python/.venv \
	  uv run ruff check . && UV_PROJECT_ENVIRONMENT=$(CURDIR)/sdk/python/.venv \
	  uv run ruff format --check .

# Formal specifications (Quint): typecheck, scenario tests, and invariant simulation.
QUINT_SPECS := \
	specs/quint/scheduler.qnt \
	specs/quint/worker.qnt \
	specs/quint/protocol.qnt \
	specs/quint/runs.qnt \
	specs/quint/instance_manager.qnt \
	specs/quint/access.qnt \
	specs/quint/tenant_guardrails.qnt \
	specs/quint/notebook.qnt
QUINT_SAMPLES ?= 2000
QUINT_STEPS ?= 30
quint-check:
	@for spec in $(QUINT_SPECS); do \
	  echo "==> quint typecheck $$spec"; \
	  quint typecheck "$$spec" || exit $$?; \
	  echo "==> quint test $$spec"; \
	  quint test --backend=typescript "$$spec" || exit $$?; \
	  echo "==> quint run $$spec ($(QUINT_SAMPLES) samples x $(QUINT_STEPS) steps)"; \
	  quint run --backend=typescript --invariant=invAll \
	    --max-samples=$(QUINT_SAMPLES) --max-steps=$(QUINT_STEPS) \
	    --verbosity=1 "$$spec" || exit $$?; \
	done

# Model-based testing & Go->Quint trace validation: generate fresh Quint traces
# and replay them against Go, plus validate recorded Go traces against Quint.
QUINT_MBT_TRACES ?= 20
QUINT_MBT_STEPS ?= 25
quint-mbt:
	@dir=$$(mktemp -d); \
	trap 'rm -rf "$$dir"' EXIT; \
	echo "==> generating $(QUINT_MBT_TRACES) bounded scheduler MBT traces"; \
	quint run --mbt --out-itf="$$dir/scheduler_bounded_mbt_{seq}.itf.json" \
	  --max-samples=$(QUINT_MBT_TRACES) --n-traces=$(QUINT_MBT_TRACES) \
	  --max-steps=$(QUINT_MBT_STEPS) --backend=typescript \
	  --invariant=invAll --verbosity=1 specs/quint/scheduler.qnt || exit $$?; \
	echo "==> generating $(QUINT_MBT_TRACES) tenant guardrails MBT traces"; \
	quint run --mbt --out-itf="$$dir/tenant_guardrails_mbt_{seq}.itf.json" \
	  --max-samples=$(QUINT_MBT_TRACES) --n-traces=$(QUINT_MBT_TRACES) \
	  --max-steps=$(QUINT_MBT_STEPS) --backend=typescript \
	  --invariant=invAll --verbosity=1 specs/quint/tenant_guardrails.qnt || exit $$?; \
	echo "==> generating $(QUINT_MBT_TRACES) instance manager MBT traces"; \
	quint run --mbt --out-itf="$$dir/instance_manager_mbt_{seq}.itf.json" \
	  --max-samples=$(QUINT_MBT_TRACES) --n-traces=$(QUINT_MBT_TRACES) \
	  --max-steps=$(QUINT_MBT_STEPS) --backend=typescript \
	  --invariant=invAll --verbosity=1 specs/quint/instance_manager.qnt || exit $$?; \
	CALCSIDE_QUINT_BOUNDED_SCHEDULER_MBT_DIR="$$dir" \
	CALCSIDE_QUINT_GUARDRAILS_MBT_DIR="$$dir" \
	CALCSIDE_QUINT_INSTANCE_MBT_DIR="$$dir" \
	CALCSIDE_QUINT_TRACE_VALIDATE=1 \
	  go -C server test -race -v \
	  -run 'TestSchedulerMBT|TestSchedulerBoundedMBT|TestTenantGuardrailsMBT|TestInstanceManagerMBT|TestProtocolAndWorkerTraceValidationScaffold' \
	  ./cmd/calcside/internal/service/serving/... \
	  ./cmd/calcside/internal/service/access/... \
	  ./internal/runtime/instance/... \
	  ./internal/nodeagent/...

# Ephemeral GCP E2E acceptance (Terraform apply -> live Go conformance -> Terraform destroy).
# Requires GCP_PROJECT=<project-id>; see infra/terraform/gcp-e2e/README.md.
gcp-e2e:
	@infra/terraform/gcp-e2e/run-e2e.sh
