package main

// wechat-onebot 适配器入口。
//
// 当前阶段：OneBot 协议层已完整可用（HTTP API + 反向 WS），微信接入层尚未接通
// → backend 为 stub，所有需要微信数据的调用返回 1403（未登录），并在 /health 里如实体现。
// 这样做的目的：协议层可以独立联调（NoneBot2 可以先接上），而不会伪造"已登录"。

import (
	"context"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"wechat-onebot/internal/onebot"
	"wechat-onebot/internal/wechat"
)

func main() {
	var (
		httpAddr = flag.String("http", env("WXOB_HTTP", "127.0.0.1:5700"), "HTTP API 监听地址")
		wsURLs   = flag.String("ws", env("WXOB_WS", ""), "反向 WebSocket 地址，逗号分隔")
		role     = flag.String("role", env("WXOB_ROLE", "universal"), "WS 角色: api|event|universal")
		token    = flag.String("token", env("WXOB_TOKEN", ""), "access_token（必填）")
		selfID   = flag.Int64("self-id", envInt("WXOB_SELF_ID", 0), "self_id（微信侧登录后由 backend 提供）")
		hbMS     = flag.Int64("heartbeat", envInt("WXOB_HEARTBEAT_MS", 5000), "心跳间隔(ms)")
	)
	flag.Parse()

	// 健康检查子命令：必须放在**一切初始化之前**。
	//
	// 踩过：原来放在后端初始化之后，healthcheck 每次都先跑完整内存扫描
	// 加 590MB 目录 walk（DetectLoginInfo），实测耗时 3229ms ——
	// 离 5s timeout 只剩 1.8s 余量，负载一高就翻成 unhealthy，
	// 属于"看起来健康其实悬着"的假绿灯。
	// 探活只需要端口能连上，跟后端状态无关，没有任何理由等初始化。
	if len(os.Args) > 1 && os.Args[1] == "health" {
		os.Exit(healthCheck(*httpAddr, *token))
	}

	cfg := onebot.Config{
		SelfID:      *selfID,
		AccessToken: *token,
		HTTPAddr:    *httpAddr,
		WSRole:      *role,
		HeartbeatMS: *hbMS,
	}
	if *wsURLs != "" {
		for _, u := range strings.Split(*wsURLs, ",") {
			if u = strings.TrimSpace(u); u != "" {
				cfg.WSURLs = append(cfg.WSURLs, u)
			}
		}
	}
	if err := onebot.ValidateConfig(cfg); err != nil {
		log.Fatalf("[onebot] 配置错误: %v", err)
	}

	// 后端选择：
	//   --backend=stub    → 未接通微信（所有数据类 API 返回 1403）
	//   --backend=mem     → 内存测试源（协议层联调，非真实微信）
	//   --backend=wechat  → **真实微信内存页读取**（默认）
	var backend onebot.Backend
	var memSrc *wechat.MemPageSource
	switch env("WXOB_BACKEND", "wechat") {
	case "mem":
		ms := wechat.NewMemSource()
		backend = wechat.NewBackend(ms, nil)
		log.Printf("[onebot] 后端=mem（测试数据源，非真实微信）")
	case "stub":
		backend = onebot.NewStubBackend()
		log.Printf("[onebot] 后端=stub（微信未接通）")
	default:
		pid := envInt("WXOB_WX_PID", 0)
		if pid == 0 {
			pid = int64(wechat.FindWeChatPID())
		}
		if pid == 0 {
			log.Fatalf("[onebot] 未找到微信进程；用 WXOB_WX_PID 指定")
		}
		memSrc = wechat.NewMemPageSource(int(pid))
		// 昵称缓存与 ID 映射同目录：都是"跨重启要记住"的轻量状态
		if dir := os.Getenv("WXOB_DATA_DIR"); dir != "" {
			memSrc.SetNickCache(dir)
		}
		if root := os.Getenv("WXOB_FILES_ROOT"); root != "" {
			if wxid, floor, ok := wechat.DetectLoginInfo(root); ok {
				memSrc.SetLogin(wxid, "")
				memSrc.SetFloorTime(floor)
				log.Printf("[onebot] 登录账号已识别（wxid 脱敏: %s），可信时间下限=%d",
					maskID(wxid), floor)
			}
		}
		if err := memSrc.Scan(); err != nil {
			log.Printf("[onebot] 首次扫描: %v（稍后重试）", err)
		} else {
			log.Printf("[onebot] 微信内存页扫描完成: %v", memSrc.Stats())
		}
		snd := wechat.NewMMojoSender()
		backend = wechat.NewBackend(memSrc, snd)
		if snd.Connected() {
			log.Printf("[onebot] 发送通道=MMojo 已接通")
		} else {
			log.Printf("[onebot] 发送通道=未接通（发送类 API 将返回 1404）")
		}
		log.Printf("[onebot] 后端=wechat 真实内存页 (pid=%d)", pid)
	}
	// 持久化 wxid ↔ OneBot ID 映射：保证重启后 ID 不变、且能反查。
	if wb, ok := backend.(*wechat.Backend); ok {
		dataDir := env("WXOB_DATA_DIR", "data")
		idm := wechat.NewIDMap(dataDir)
		wb.SetIDMap(idm)
		log.Printf("[onebot] ID 映射表=%s（已载入 %d 条）", dataDir, idm.Len())

		// 事件游标持久化：让适配器重启后接着上次位置，不丢停机期间的消息。
		cpath := env("WXOB_CURSOR_FILE", dataDir+"/cursor.json")
		wb.SetCursorStore(wechat.NewCursorStore(cpath))
		log.Printf("[onebot] 事件游标=%s", cpath)
	}

	// self_id 的真实来源：微信登录账号。
	// 命令行/环境变量给的值只是覆盖项；没给就用登录账号派生（hashID 规则）。
	if wb, ok := backend.(*wechat.Backend); ok {
		if li, err := wb.Login(); err == nil && li.UserID != 0 {
			if cfg.SelfID == 0 {
				cfg.SelfID = li.UserID
				wb.SetSelfID(li.UserID)
				log.Printf("[onebot] self_id 取自登录账号: %d", li.UserID)
			} else {
				wb.SetSelfID(cfg.SelfID)
				log.Printf("[onebot] self_id 由配置指定: %d", cfg.SelfID)
			}
		}
	}

	srv := onebot.New(cfg, backend)
	// 微信扩展能力（wechat_* 动作）单独注入：标准协议层不认识微信概念。
	if eb, ok := backend.(onebot.ExtensionBackend); ok {
		srv.SetExtensionBackend(eb)
		log.Printf("[onebot] 微信扩展 API 已挂载")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer func() {
		if wb, ok := backend.(*wechat.Backend); ok {
			if m := wb.IDMap(); m != nil {
				if err := m.Save(); err != nil {
					log.Printf("[onebot] ID 映射表保存失败: %v", err)
				} else {
					log.Printf("[onebot] ID 映射表已保存（%d 条）", m.Len())
				}
			}
		}
	}()
	defer cancel()

	// 内存页来源需要周期重扫：微信把新页读进来我们才看得见。
	if memSrc != nil {
		interval := 15 * time.Second
		if v := os.Getenv("WXOB_SCAN_INTERVAL"); v != "" {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				interval = d
			}
		}
		memSrc.StartAutoScan(ctx, interval)
		log.Printf("[onebot] 内存页自动重扫间隔=%s", interval)
	}

	log.Printf("[onebot] 启动 self_id=%d http=%s ws=%v role=%s", cfg.SelfID, cfg.HTTPAddr, cfg.WSURLs, cfg.WSRole)
	srv.Start(ctx)
	log.Printf("[onebot] 已退出")
}

func healthCheck(addr, token string) int {
	// 探活只能连**回环**。
	//
	// 踩过：这里原来直接连传入的 addr，而 compose 把它设成 0.0.0.0:5700。
	// Linux 内核把 0.0.0.0 当"任意地址"解析到回环，所以碰巧能通——
	// 但那是副作用不是契约，换平台/换 Go 版本就可能连不上。
	// 监听 0.0.0.0 是容器内正确做法，探活则必须显式指定回环。
	if host, port, err := net.SplitHostPort(addr); err == nil {
		if host == "" || host == "0.0.0.0" || host == "::" {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
	}
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return 1
	}
	c.Close()
	return 0
}

// maskID 对账号标识脱敏：保留前缀 4 位 + 后 2 位，中间用 * 代替。
// 日志纪律：不写完整 wxid / 手机号 / 昵称明文。
func maskID(s string) string {
	if len(s) <= 8 {
		return "***"
	}
	return s[:5] + "***" + s[len(s)-2:]
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int64) int64 {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	var n int64
	for _, ch := range v {
		if ch < '0' || ch > '9' {
			return def
		}
		n = n*10 + int64(ch-'0')
	}
	return n
}
