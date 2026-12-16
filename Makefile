# GateHub 构建与开发入口
# 说明：Windows 开发机可能没有 make，等价的 PowerShell 脚本见 scripts/dev.ps1。

GO       ?= go
PNPM     ?= pnpm
BIN      := bin
VERSION  ?= 0.1.0
LDFLAGS  := -s -w -X main.version=$(VERSION)
GOFLAGS  := -trimpath

.PHONY: all build build-gateway build-worker build-cli test test-race lint vet cover web web-build web-install web-embed web-embed-check migrate-up migrate-down run clean fmt check ci

all: check web-build web-embed build

## 构建全部二进制（静态链接，CGO_ENABLED=0 由 CI/部署脚本设置）
build: build-gateway build-worker build-cli

build-gateway:
	$(GO) build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BIN)/gatehub ./cmd/gateway

build-worker:
	$(GO) build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BIN)/gatehub-worker ./cmd/worker

build-cli:
	$(GO) build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BIN)/gatehubctl ./cmd/cli

## 测试
test:
	$(GO) test ./...

test-race:
	CGO_ENABLED=1 $(GO) test -race ./...

cover:
	$(GO) test -coverprofile=coverage/cover.out ./... && $(GO) tool cover -func=coverage/cover.out | tail -n 20

## 静态检查
vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

lint: vet
	@command -v golangci-lint >/dev/null 2>&1 && golangci-lint run || echo "golangci-lint 未安装，跳过"

## 一键检查（提交前）
check: fmt vet test

## 前端
web-install:
	cd web && $(PNPM) install

web:
	cd web && $(PNPM) run dev

web-build:
	cd web && $(PNPM) run build

## 把前端产物编进二进制（前后端不分离形态：单个 gatehub 即可提供站点）
web-embed:
	./scripts/web-embed.sh

web-embed-check:
	./scripts/web-embed.sh --check

## 数据库迁移（需要 MySQL）
migrate-up:
	$(GO) run ./cmd/cli migrate up

migrate-down:
	$(GO) run ./cmd/cli migrate down 1

## 本地运行（内存存储，零外部依赖）
run: build-gateway
	$(BIN)/gatehub --config config.local.yaml --listen 127.0.0.1:8420

clean:
	rm -rf $(BIN) coverage web/.output web/.nuxt
	./scripts/web-embed.sh --clean || true

## CI 等价命令（含前端内嵌：产物先构建，再进二进制）
ci: check web-build web-embed build