# wechat-onebot 运行镜像
#
# 三条硬约束（决定了这个 Dockerfile 的形状）：
#
# 1. 读数据靠 /proc/<微信pid>/mem
#    → 必须与微信在同一个 PID 命名空间（--pid=host 或 sidecar 模式）
#    → 必须有 CAP_SYS_PTRACE 且 kernel.yama.ptrace_scope 放行
#    容器**不能**自己起微信（微信在宿主上跑，容器只是旁路读取方）
#
# 2. 微信本体不随镜像分发
#    → 镜像里不含任何腾讯二进制；宿主的 /opt/wechat 以只读方式挂进来
#
# 3. 非 root 运行
#    → 用固定的 uid/gid，容器内不切 root
#
FROM golang:1.22-bookworm AS build
WORKDIR /src
# 先只拷 go.mod 让它单独成层：依赖不变时这层命中缓存
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
# 必须 CGO_ENABLED=1：微信用 Zstd 压缩 message_content，
# 纯 Go 构建会把群消息/拍一拍/卡片全变成空文本。
# 链接系统 libzstd（debian 镜像自带），不留其它 cgo 依赖。
RUN CGO_ENABLED=1 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X wechat-onebot/internal/onebot.Version=${VERSION}" \
      -o /out/wechat-onebot ./cmd/onebot && \
    /out/wechat-onebot --version 2>/dev/null || true

# ---------- 运行镜像 ----------
FROM debian:12-slim

# 只装"读 /proc + 跑 Go 二进制"必需的东西。
# 不装 X 库、不装 xvfb —— 微信不在这个容器里跑。
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates tini libcap2-bin util-linux libzstd1; \
    rm -rf /var/lib/apt/lists/*

COPY --from=build /out/wechat-onebot /usr/local/bin/wechat-onebot
COPY docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/wechat-onebot /usr/local/bin/entrypoint.sh && \
    # 非 root 用户默认不持有任何 capability（CapEff=0）。
    # SYS_PTRACE 虽然在 bounding set 里，但不会自动进入有效集。
    # 用文件能力把它绑到二进制上：只有这个程序能读别的进程内存，
    # 而不是把整个容器提权。
    setcap cap_sys_ptrace+ep /usr/local/bin/wechat-onebot && \
    getcap /usr/local/bin/wechat-onebot

# 固定 uid/gid：宿主挂进来的数据目录属主必须是这个 uid，否则读不了
RUN groupadd -g 10001 wx && \
    useradd -u 10001 -g 10001 -M -s /usr/sbin/nologin wx && \
    mkdir -p /data /run/wxob && \
    chown -R 10001:10001 /data /run/wxob

# 不写 USER：entrypoint 需要 root 起步才能设置 ambient capability，
# 随后立刻 setpriv 降权到 1000。最终进程仍是非 root。
ENV WXOB_HTTP=127.0.0.1:5700 \
    WXOB_DATA_DIR=/data \
    WXOB_SCAN_INTERVAL=15s

EXPOSE 5700
VOLUME ["/data"]

# 健康检查调二进制自带的 health 子命令（它自己带 token 探 /health）
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
  CMD ["/usr/local/bin/wechat-onebot", "health"]

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/entrypoint.sh"]
