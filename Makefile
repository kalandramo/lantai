MODULE := github.com/kalandramo/lantai
GO ?= go
BUF ?= buf
SQLC ?= sqlc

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

## 行为性检查（C15 §7.2）
lint: structure-check dep-check
	golangci-lint run ./...

test:
	$(GO) test ./... -race -count=1

proto-lint:
	$(BUF) lint

proto-breaking:
	$(BUF) breaking --against '.git#branch=main'

migrate-up:
	migrate -path migrations -database "$$LANTAI_DB_DSN" up

sqlc-generate:
	$(SQLC) generate

gen: proto-lint sqlc-generate
	$(BUF) generate

build:
	$(GO) build ./...

## 一次性建骨架（新环境初始化用）
scaffold:
	bash scripts/scaffold.sh