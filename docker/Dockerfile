# syntax=docker/dockerfile:1.6
# ---------- stage 1: 构建 Go 适配器（静态二进制） ----------
FROM golang:1.22-bookworm AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w -X wechat-onebot/internal/onebot.Version=$(date +%Y%m%d)" \
      -o /out/wechat-onebot ./cmd/onebot

# ---------- stage 2: 微信底包（裁剪，独立层） ----------
# 说明：微信本体需用户在构建时提供（见 docs/02 §7.1），此处只声明放置点，不含任何腾讯二进制
FROM debian:12-slim AS wechat
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      libglib2.0-0 libnss3 libnspr4 libdbus-1-3 libfontconfig1 libfreetype6 \
      libpng16-16 libbz2-1.0 libbrotli1 libexpat1 libpcre2-8-0 libstdc++6 libatomic1 \
      libx11-6 libx11-xcb1 libxcomposite1 libxrender1 libxrandr2 libxdamage1 \
      libxcb1 libxcb-glx0 libxcb-icccm4 libxcb-image0 libxcb-keysyms1 libxcb-randr0 \
      libxcb-render0 libxcb-render-util0 libxcb-shape0 libxcb-shm0 libxcb-sync1 \
      libxcb-util1 libxcb-xfixes0 libxcb-xkb1 libxkbcommon0 libxkbcommon-x11-0 \
      libxau6 libxdmcp6 libxext6 xvfb fonts-wqy-microhei; \
    rm -rf /var/lib/apt/lists/*
COPY --from=wechat-src / /opt/wechat
ENV WECHAT_HOME=/opt/wechat

# ---------- stage 3: 运行镜像（适配层） ----------
FROM wechat AS runtime
COPY --from=build /out/wechat-onebot /usr/local/bin/wechat-onebot
COPY docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh && \
    useradd -m -u 10001 -s /usr/sbin/nologin wx && \
    mkdir -p /data && chown -R wx:wx /data
USER wx
ENV DISPLAY=:99 \
    QT_QPA_PLATFORM=xcb \
    WXOB_HTTP=127.0.0.1:5700
EXPOSE 5700
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=120s --retries=3 \
  CMD ["/usr/local/bin/wechat-onebot", "health"]
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
