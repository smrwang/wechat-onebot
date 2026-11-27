# Docker 部署

## 一条命令

```bash
cp .env.example .env          # 填 WXOB_TOKEN（必填）与 WXOB_WS
docker compose -f docker/docker-compose.yml up -d --build
docker compose -f docker/docker-compose.yml logs -f
```

## 微信本体放置

镜像**不含**腾讯二进制（合规与体积考虑）。构建前把裁剪后的微信目录放到：

```
docker/wechat-root/            # 对应 Dockerfile 的 wechat-src 上下文
├── wechat
├── libilink2.so …
└── （已删除 RadiumWMPF/、wxocr/、crashpad_handler）
```

裁剪步骤见 `docs/00-stage1-research.md` §6.1（683 MB → 236 MB，实测）。

## 依赖清单（底包 apt 安装项）

X11/xcb 家族 17 项、glib/nss/nspr/dbus/fontconfig/freetype/png/bz2/brotli/expat/pcre2、
stdc++/atomic、xkbcommon(+x11)、xvfb、中文字体（wqy-microhei，约 4 MB）。

**不需要**：桌面环境、窗口管理器、VNC、OCR 组件、GPU 驱动。

## 持久化与权限

| 路径 | 内容 | 说明 |
|---|---|---|
| `/data`（挂载 `./data`） | 登录态 `~/.xwechat` | 容器内属主 uid 10001（`wx`）；宿主机需 `chown -R 10001:10001 ./data` |
| `/tmp`（tmpfs 96m） | 多媒体临时文件 | 不落盘；容器重启即清空 |
| `/run/wxonebot`（tmpfs 1m） | hook socket | 0600 |

## 生命周期

`entrypoint.sh` 固定顺序：**Xvfb → 微信 → 适配器**。任一子进程退出 → 容器结束 → `restart: unless-stopped` 拉起。
`WXOB_TOKEN` 缺失时直接 `exit 78`（不进入半启动状态）。

## 健康检查与 degraded 的区别

| 状态 | `/health` 返回 | 含义 |
|---|---|---|
| 正常 | `200 {"ok":true,"online":true}` | 微信已登录且数据源可用 |
| **degraded** | `503 {"ok":false,"backend":"degraded"}` | 进程活着但微信未登录/数据源不可用 |
| 未接通 | `503 {"ok":false,"backend":"stub"}` | 当前默认状态（微信接入层未完成） |

> degraded 与"进程死了"必须区分：前者容器不该重启，后者才该重启。

## 资源限制

```yaml
deploy:
  resources:
    limits:      { memory: 900m, cpus: "1.0" }   # cgroup v2 memory.max
    reservations:{ memory: 700m }                 # memory.high
```

实测参考（宿主直跑，非容器）：微信主进程 PSS 152–166 MB，Xvfb 14 MB（关 GLX）。
容器内需加页缓存余量，故硬限取 900m。

## 尚未验证

Docker 未安装（人工事项 H2），以上为文件与静态校验结果；容器内实测待 H2 完成后补。
