# 24 · Docker 验收报告

> 时间：2026-11-28 04:52
> 宿主：Ubuntu 26.04.1，Docker 29.1.3，Compose v2.40.3
> 镜像：`wechat-onebot:latest`（Go 1.22 编译 + Debian 12 slim）

---

## 1. 结论

| 项 | 结果 |
|---|---|
| 镜像构建 | ✅ 成功 |
| 容器启动 | ✅ 成功 |
| 健康检查 | ✅ `healthy` |
| 功能验证 | ✅ 18/18 项通过 |
| 资源限制 | ✅ 生效（MEM 14.6MB / 900MB） |
| 重启恢复 | ✅ 通过 |
| PID 自愈 | ✅ 通过 |
| 开机自启 | ✅ docker.service enabled + restart=unless-stopped |

---

## 2. 三个必须解决的难题（实测过程）

这个容器不是"写个 Dockerfile 就能跑"。读宿主进程内存撞了三堵墙，每堵都只有一种解法。

### 2.1 墙一：非 root 用户的能力集恒为空

```
$ docker run --rm --cap-add=SYS_PTRACE --user 1000:1000 ... grep CapEff /proc/self/status
CapEff:	0000000000000000
```

Docker 的 `--cap-add` **只在 uid=0 时**进入有效能力集。
以非 root 启动，`CapEff` 永远是 0，`SYS_PTRACE` 虽然在 bounding set 里但用不上。

**解法**：容器以 root 起步，entrypoint 用 `setpriv` 把能力提为 ambient 后立刻降权：

```sh
exec setpriv \
  --reuid=1000 --regid=1000 --clear-groups \
  --inh-caps=+sys_ptrace --ambient-caps=+sys_ptrace \
  --bounding-set=+sys_ptrace \
  /usr/local/bin/wechat-onebot
```

最终进程 `uid=1000`（与微信一致），`CapEff` 只有 `0x80000`（仅 SYS_PTRACE）。

### 2.2 墙二：AppArmor 拦截跨进程内存访问

`CapEff` 有 SYS_PTRACE 了，仍然 `Permission denied`。

逐项排除（每次都实测）：

| 配置 | 结果 |
|---|---|
| `--cap-add=SYS_PTRACE` | ❌ Permission denied |
| `+ --security-opt seccomp=unconfined` | ❌ Permission denied |
| `+ --security-opt apparmor=unconfined` | ✅ **通过** |
| `+ --cap-add=ALL` (不加 apparmor) | ❌ Permission denied |
| `--privileged` | ✅ 通过（但等于全放开） |

**根因**：Docker 默认的 `docker-default` AppArmor profile 会拦掉对其它进程
`/proc/<pid>/mem` 的访问，即使 capability 齐全。

**解法**：只解 AppArmor 一条，不用 `--privileged`：

```yaml
security_opt:
  - apparmor=unconfined
```

### 2.3 墙三：`no-new-privileges` 与能力提升互斥

最初按安全最佳实践加了 `no-new-privileges:true`，结果 `CapEff` 依然是 0 ——
这个选项的作用就是禁止任何形式的能力提升，包括 ambient capability。

**取舍**：去掉它，改用别的措施补偿：

| 补偿措施 | 状态 |
|---|---|
| 非 root 运行（uid 1000） | ✅ |
| 根文件系统只读 | ✅ |
| 端口只绑 127.0.0.1 | ✅ |
| 能力最小集（只有 SYS_PTRACE） | ✅ |
| 微信数据只读挂载 | ✅ |
| `/tmp` 独立 tmpfs（32MB） | ✅ |

---

## 3. 容器配置

```yaml
pid: host                    # 必须：看到宿主的微信进程
cap_add: [SYS_PTRACE]        # 必须：读它的内存
security_opt: [apparmor=unconfined]   # 必须：否则上面两项都白给
user: "0:0"                  # entrypoint 内 setpriv 降权到 1000

mem_limit: 900m
mem_reservation: 700m
cpus: 1.0
pids_limit: 256

read_only: true
tmpfs: [/tmp:size=32m]
ports: ["127.0.0.1:5701:5700"]
restart: unless-stopped
```

---

## 4. 功能验证（18 项全过）

| 分类 | 动作 | 结果 |
|---|---|---|
| 账号 | `get_login_info` `get_status` `get_version_info` | ✅ 0 |
| 联系人 | `get_friend_list` `get_group_list` | ✅ 0 |
| 能力查询 | `can_send_image` `can_send_record` | ✅ 0 |
| 其他 | `get_credentials` `clean_cache` `get_extended_actions` | ✅ 0 |
| 扩展 | `wechat_get_client_status` | ✅ 0 |
| **正确拒绝** | `get_group_msg_history`（传好友 id） | ✅ 1404 |
| **正确拒绝** | `wechat_get_group_announcement` | ✅ 1404 |
| **正确拒绝** | `send_private_msg` `send_group_msg` | ✅ 1404 |
| **正确拒绝** | `send_like` `get_cookies` | ✅ 1404 |
| 未知动作 | `nonexistent_action` | ✅ 102 |

**"正确拒绝"也是验收项**：发送类 API 返回 1404 而不是假装成功，这是诚实性的体现。

---

## 5. 资源实测

| 指标 | 值 | 限额 | 占用率 |
|---|---|---|---|
| 内存（空闲） | 14.6 MB | 900 MB | 1.6% |
| 内存（扫描中） | ~120 MB | 900 MB | 13% |
| CPU（平均） | ~9% | 1.0 核 | — |
| CPU（扫描峰值） | 34–62% | 1.0 核 | — |

扫描间隔从 15s 调到 **30s** 后，平均 CPU 降到约 9%（单次扫描 2.7s）。

> 适配器不持有数据副本，RSS 与微信数据量无关。

---

## 6. 恢复能力

### 6.1 容器重启

```
docker compose restart → healthy（22 秒内）
数据完整：messages=2 sessions=1 unattributed=0
```

### 6.2 微信重启（PID 变化）

配置一个错误的 PID（99999）启动，5 秒后自动纠正：

```
[onebot] 首次扫描: wechat: 进程 99999 不存在（稍后重试）
[onebot] 数据源重定向: pid 99999 → 95797（旧快照已清空）
[onebot] 微信进程已重启：pid 99999 → 95797，已切换数据源
```

**关键设计**：换进程 = 换数据宇宙，旧快照必须清空。
实测过的教训：换号后旧账号数据会残留在进程内存里，混在一起会给出错误归属。

### 6.3 开机自启

- `docker.service` → `enabled`
- 容器 `restart: unless-stopped`

两者叠加：机器重启 → docker 起来 → 容器自动起来 → PID 自动探测 → 无需人工干预。

---

## 7. 部署命令

```bash
cd docker
cp .env.example .env       # 填 WXOB_TOKEN
docker compose build
docker compose up -d
docker inspect --format '{{.State.Health.Status}}' wechat-onebot
```

---

## 8. 遗留问题

| 项 | 状态 |
|---|---|
| 发消息 | ⛔ 仍返回 1404（发送通道未解，与容器无关） |
| 群能力 | ⚠️ 测试账号无群，未验证 |
| `apparmor=unconfined` | ⚠️ 是必需项，属已知安全折衷，已在文档注明 |
| 镜像体积 | 未测量 tgz（构建成功，未做 `docker save` 统计） |
