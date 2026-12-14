MODULE := github.com/kalandramo/lantai
GO ?= go
BUF ?= buf
SQLC ?= sqlc
MIGRATE ?= migrate

# 本地开发默认连 lantai-pg（5434）；CI 或自定义环境显式传 LANTAI_DB_DSN 覆盖。
ifeq ($(strip $(LANTAI_DB_DSN)),)
LANTAI_DB_DSN := postgres://postgres:lantai@localhost:5434/lantai?sslmode=disable
endif

.PHONY: lint test gen structure-check dep-check tenant-isolation-check capability-lint \
        proto-lint proto-breaking migrate-up sqlc-generate build

## 结构性检查（C15 §7.1）
structure-check:
	$(GO) run ./tools/structurecheck

dep-check:
	$(GO) run ./tools/depcheck

tenant-isolation-check:
	$(GO) run ./tools/tenantcheck ./internal/workflow/store ./internal/controlplane

capability-lint:
	$(GO) run ./tools/capabilitylint ./capabilities

# golangci-lint 版本必须与 .github/workflows/lint.yml 一致（当前 v2.15.0）：
#   go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
lint: structure-check dep-check
	golangci-lint run ./...

test:
	$(GO) test ./... -race -count=1

# 使用独立、已迁移的 PG16 测试库；缺少连接或服务不可用必须失败（B1 R-GATE3）。
.PHONY: test-integration
test-integration:
	@test -n "$(LANTAI_TEST_DB_DSN)" || (echo 'LANTAI_TEST_DB_DSN is required (dedicated PG16 test database)' >&2; exit 1)
	LANTAI_TEST_DB_DSN="$(LANTAI_TEST_DB_DSN)" $(GO) test -tags=integration ./internal/workflow/engine -race -count=1

proto-lint:
	$(BUF) lint

proto-breaking:
	$(BUF) breaking --against '.git#branch=main'

migrate-up:
	$(MIGRATE) -path migrations -database "$(LANTAI_DB_DSN)" up

sqlc-generate:
	$(SQLC) generate

gen: proto-lint sqlc-generate
	$(BUF) generate

build:
	$(GO) build ./...

## 一次性建骨架（新环境初始化用）
scaffold:
	bash scripts/scaffold.sh
