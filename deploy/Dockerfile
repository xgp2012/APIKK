# syntax=docker/dockerfile:1.7
# ---------------------------------------------------------------------------
# GateHub 多阶段构建（plan 14.9 / 16.5）
#   · builder：golang:1.24，CGO_ENABLED=0 + -trimpath，产出三个静态二进制
#   · runtime：distroless/static:nonroot（无 shell、无包管理器、非 root 65532）
#
# 构建：
#   docker build -f deploy/Dockerfile -t ghcr.io/gatehub/gatehub:latest .
# 运行（lite 单进程）：
#   docker run -d --name gatehub -p 80:80 -p 443:443 \
#     -v gatehub-data:/var/lib/gatehub -v gatehub-etc:/etc/gatehub \
#     -e GATEHUB_LITE=true ghcr.io/gatehub/gatehub:latest
#
# 说明：镜像内三个后端二进制默认「自带站点」——前端产物经 //go:embed 编进 gatehub，
# 因此 lite 形态单进程即可提供站点 + 数据面 + 控制面，不需要 web 目录或 Node 运行时。
# 构建前置一步（仓库根目录）：
#   cd web && pnpm build && cd .. && ./scripts/web-embed.sh
# 同步后的 internal/webui/assets 会随下方 `COPY internal ./internal` 进入 builder 阶段；
# 未同步时镜像仍可构建，只是只提供 API（`gatehub -version` 会显示 web_embedded=false）。
# full 形态的 Nuxt SSR 产物由 deploy/docker-compose.yml 的 web 服务（官方 Node 镜像）承载。
# ---------------------------------------------------------------------------

ARG GO_VERSION=1.24

# ============================ builder ============================
FROM golang:${GO_VERSION}-bookworm AS builder

ARG VERSION=0.1.0
# 可复现构建（plan 14.9）：固定 trimpath、关闭 CGO、记录源时间戳
ARG SOURCE_DATE_EPOCH=1700000000

ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOFLAGS=-trimpath \
    GOTOOLCHAIN=local \
    SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH}

WORKDIR /src

# 先只拷依赖清单，命中模块缓存层
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# 只拷需要的源码目录，避免把 web/node_modules 拖进构建上下文
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
COPY api ./api

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/gatehub ./cmd/gateway && \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/gatehub-worker ./cmd/worker && \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/gatehubctl ./cmd/cli

# 健康探针：distroless 无 shell/curl，用一个 20 行的静态 Go 程序代替
# （只写在构建阶段，不进入仓库源码树，因此不影响 go test ./...）
RUN mkdir -p /src/tools/gh-health && cat > /src/tools/gh-health/main.go <<'GOEOF'
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	url := flag.String("url", "", "HTTP 探针地址（期望 2xx）")
	proc := flag.String("proc", "", "检查 /proc/1/cmdline 是否包含该子串（进程活性弱探针）")
	timeout := flag.Duration("timeout", 3*time.Second, "超时")
	flag.Parse()

	if *proc != "" {
		b, err := os.ReadFile("/proc/1/cmdline")
		if err != nil {
			fmt.Fprintln(os.Stderr, "proc:", err)
			os.Exit(1)
		}
		if !strings.Contains(strings.ReplaceAll(string(b), "\x00", " "), *proc) {
			fmt.Fprintf(os.Stderr, "pid1 不含 %q：%s\n", *proc, b)
			os.Exit(1)
		}
		return
	}
	if *url == "" {
		fmt.Fprintln(os.Stderr, "需要 -url 或 -proc")
		os.Exit(2)
	}
	c := &http.Client{Timeout: *timeout}
	resp, err := c.Get(*url)
	if err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		fmt.Fprintf(os.Stderr, "probe: HTTP %d\n", resp.StatusCode)
		os.Exit(1)
	}
}
GOEOF
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags "-s -w" -o /out/gh-health ./tools/gh-health

RUN mkdir -p /out/data /out/etc /out/log

# ============================ runtime ============================
# distroless static：无 shell、无包管理器，含 CA 证书与时区库
FROM gcr.io/distroless/static:nonroot

ARG VERSION=0.1.0

LABEL org.opencontainers.image.title="GateHub" \
      org.opencontainers.image.description="OpenAI 兼容的多模型 AI API 网关" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.licenses="Apache-2.0"

# 非 root（65532 = distroless nonroot 用户）
USER 65532:65532

COPY --from=builder /out/gatehub        /usr/local/bin/gatehub
COPY --from=builder /out/gatehub-worker /usr/local/bin/gatehub-worker
COPY --from=builder /out/gatehubctl     /usr/local/bin/gatehubctl
COPY --from=builder /out/gh-health      /usr/local/bin/gh-health
# 可写目录（属主 65532，配合 -v 命名卷或只读根文件系统）
COPY --from=builder --chown=65532:65532 /out/data /var/lib/gatehub
COPY --from=builder --chown=65532:65532 /out/etc  /etc/gatehub
COPY --from=builder --chown=65532:65532 /out/log  /var/log/gatehub

WORKDIR /var/lib/gatehub
ENV GOMEMLIMIT=1536MiB \
    GATEHUB_CONFIG=/etc/gatehub/config.yaml

EXPOSE 8420 8421 443

# 镜像级健康探针：/readyz 200 才算就绪（DB/Redis/迁移版本都会检查）
HEALTHCHECK --interval=15s --timeout=3s --start-period=20s --retries=3 \
    CMD ["/usr/local/bin/gh-health", "-url", "http://127.0.0.1:8420/readyz"]

# 默认入口：网关（lite 形态即单进程全功能；full 形态由 compose 覆盖 command）
ENTRYPOINT ["/usr/local/bin/gatehub"]
CMD ["serve", "--config", "/etc/gatehub/config.yaml"]