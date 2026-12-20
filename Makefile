MODULE := github.com/kalandramo/lantai
GO ?= go
BUF ?= buf
SQLC ?= sqlc
MIGRATE ?= migrate
BALD_VERSION ?= $(shell tr -d '\n' < tools/bald-cli-version)
BALD ?= $(GO) run github.com/kalandramo/bald/cli/cmd/bald@$(BALD_VERSION)

# 本地开发默认连 lantai-pg（5434）；CI 或自定义环境显式传 LANTAI_DB_DSN 覆盖。
ifeq ($(strip $(LANTAI_DB_DSN)),)
LANTAI_DB_DSN := postgres://postgres:lantai@localhost:5434/lantai?sslmode=disable
endif

.PHONY: lint test gen structure-check dep-check tenant-isolation-check capability-lint \
        proto-lint proto-breaking migrate-up migrate-test-up sqlc-generate build bald-gen-check

## 结构性检查（C15 §7.1）
structure-check:
	$(GO) run ./tools/structurecheck

dep-check:
	$(GO) run ./tools/depcheck

tenant-isolation-check:
	$(GO) run ./tools/tenantcheck ./internal/workflow/store ./internal/controlplane ./internal/platform

capability-lint:
	$(GO) run ./tools/capabilitylint ./capabilities

# golangci-lint 版本必须与 .github/workflows/lint.yml 一致（当前 v2.15.0）：
#   go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
lint: structure-check dep-check
	golangci-lint run ./...

test:
	$(GO) test ./... -race -count=1

.PHONY: vet
vet:
	$(GO) vet ./...

# 使用独立、已迁移的 PG16 测试库；缺少连接或服务不可用必须失败（B1 R-GATE3）。
.PHONY: test-integration
.PHONY: test-containers
test-containers:
	python3 test/chaos/run_integration.py

.PHONY: test-gvisor-containers
test-gvisor-containers:
	python3 test/chaos/run_gvisor.py

test-integration:
	@test -n "$(LANTAI_TEST_DB_DSN)" || (echo 'LANTAI_TEST_DB_DSN is required (dedicated PG16 test database)' >&2; exit 1)
	@test -n "$(LANTAI_TEST_NATS_URL)" || (echo 'LANTAI_TEST_NATS_URL is required (dedicated JetStream server)' >&2; exit 1)
	LANTAI_TEST_DB_DSN="$(LANTAI_TEST_DB_DSN)" LANTAI_TEST_NATS_URL="$(LANTAI_TEST_NATS_URL)" $(GO) test -tags=integration ./internal/workflow/engine ./internal/platform -race -count=1

# Seed, claim and measure 100k workflow rows inside a transaction, then rollback.
# This isolates database/scheduler hot-path capacity from plugin execution time.
.PHONY: workflow-load-test
workflow-load-test:
	@test -n "$(LANTAI_TEST_DB_DSN)" || (echo 'LANTAI_TEST_DB_DSN is required (dedicated disposable PG16 database)' >&2; exit 1)
	psql "$(LANTAI_TEST_DB_DSN)" -X -v ON_ERROR_STOP=1 -f test/chaos/workflow_load.sql

proto-lint:
	$(BUF) lint

proto-breaking:
	$(BUF) breaking --against '.git#branch=main'

migrate-up:
	$(MIGRATE) -path migrations -database "$(LANTAI_DB_DSN)" up

migrate-test-up:
	@test -n "$(LANTAI_TEST_DB_DSN)" || (echo 'LANTAI_TEST_DB_DSN is required (dedicated PG16 test database)' >&2; exit 1)
	$(MIGRATE) -path migrations -database "$(LANTAI_TEST_DB_DSN)" up

sqlc-generate:
	$(SQLC) generate

gen: proto-lint sqlc-generate
	$(BUF) generate

build:
	$(GO) build ./...

.PHONY: deno-cache test-deno
deno-cache:
	NPM_CONFIG_REGISTRY=https://registry.npmjs.org deno cache --config sdk/typescript/deno.json sdk/typescript/host/main.ts sdk/typescript/host/worker.ts sdk/typescript/examples/uppercase.ts sdk/typescript/test/fixtures/probe.ts sdk/typescript/channel/feishu/main.ts sdk/typescript/channel/feishu/ingress.ts sdk/typescript/channel/feishu/ingress_probe.ts sdk/typescript/channel/feishu/webhook.ts sdk/typescript/channel/feishu/webhook_host.ts sdk/typescript/channel/feishu/resource_server.ts sdk/typescript/channel/feishu/long_connection.ts sdk/typescript/channel/feishu/ingress_test.ts sdk/typescript/channel/feishu/webhook_test.ts sdk/typescript/channel/feishu/webhook_host_test.ts

test-deno: deno-cache
	deno check --config sdk/typescript/deno.json sdk/typescript/host/main.ts sdk/typescript/host/worker.ts sdk/typescript/examples/uppercase.ts sdk/typescript/test/fixtures/probe.ts sdk/typescript/channel/feishu/main.ts sdk/typescript/channel/feishu/ingress.ts sdk/typescript/channel/feishu/ingress_probe.ts sdk/typescript/channel/feishu/webhook.ts sdk/typescript/channel/feishu/webhook_host.ts sdk/typescript/channel/feishu/resource_server.ts sdk/typescript/channel/feishu/long_connection.ts sdk/typescript/channel/feishu/ingress_test.ts sdk/typescript/channel/feishu/webhook_test.ts sdk/typescript/channel/feishu/webhook_host_test.ts
	deno lint --config sdk/typescript/deno.json sdk/typescript
	cd sdk/typescript && deno test --allow-env=GRPC_NODE_VERBOSITY,GRPC_VERBOSITY,GRPC_NODE_TRACE,GRPC_TRACE,GRPC_SSL_CIPHER_SUITES,GRPC_DEFAULT_SSL_ROOTS_FILE_PATH,GRPC_EXPERIMENTAL_ENABLE_OUTLIER_DETECTION,GRPC_NODE_USE_ALTERNATIVE_RESOLVER,grpc_proxy,https_proxy,http_proxy,no_grpc_proxy,no_proxy --config deno.json channel/feishu/ingress_test.ts channel/feishu/webhook_test.ts channel/feishu/webhook_host_test.ts
	$(GO) test -tags=deno_integration ./internal/plugin/host ./internal/platform -race -count=1 -timeout=60s

bald-gen-check:
	$(BALD) gen verify --spec appspec.json --out .

## 一次性建骨架（新环境初始化用）
scaffold:
	bash scripts/scaffold.sh

# Full scheduler/transition workload on a disposable PG16 + JetStream.
.PHONY: workflow-execution-load workflow-execution-load-containers
workflow-execution-load-containers:
	python3 test/chaos/run_integration.py --suite workflow-load

.PHONY: temporal-workflow-load-containers
temporal-workflow-load-containers:
	python3 test/chaos/run_temporal_load.py

.PHONY: mixed-workflow-runtime-containers
mixed-workflow-runtime-containers:
	python3 test/chaos/run_mixed_runtime.py

.PHONY: workflow-engine-process-containers
workflow-engine-process-containers:
	LANTAI_WORKFLOW_ENGINE_PROCESS=1 python3 test/chaos/run_mixed_runtime.py

workflow-execution-load:
	$(GO) test -tags=integration,workflow_load ./internal/platform -run '^TestWorkflowExecutionLoad$$' -v -count=1 -timeout=30m
