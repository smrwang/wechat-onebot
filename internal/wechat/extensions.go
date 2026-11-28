package wechat

import (
	"errors"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"wechat-onebot/internal/onebot"
)

// 微信扩展能力的 Backend 实现。
//
// 诚实性要求（贯穿全文件）：
//   · 能拿到的数据给真实值
//   · 拿不到的实现返回 ErrNoAbility（1404），不返回空结构冒充成功
//   · 需要发送能力的（建群/改群公告），发送未接通时明确返回 1404

// ---- 客户端状态 ----

// ClientStatus 返回微信客户端运行态。
//
// 数据来源全部是 /proc 与本进程配置，不猜测、不编造。
func (b *Backend) ClientStatus() (map[string]any, error) {
	b.mu.RLock()
	src := b.src
	b.mu.RUnlock()

	out := map[string]any{
		"pid":         0,
		"running":     false,
		"datasource":  "memory-page",
		"scan_stats":  map[string]any{},
		"rate_limit":  b.RateLimitState(),
		"cursor":      b.CursorState(),
		"captured_at": time.Now().Unix(),
	}

	ms, ok := src.(*MemPageSource)
	if !ok || ms == nil {
		return out, nil
	}
	pid := ms.PID()
	out["pid"] = pid
	out["running"] = pid > 0 && processAlive(pid)
	out["scan_stats"] = ms.Stats()

	// 登录态
	if li, err := ms.Login(); err == nil && li.WxID != "" {
		out["logged_in"] = true
		out["nickname"] = li.Nickname
		// wxid 脱敏：只保留后 4 位，避免日志/接口泄露完整账号
		out["wxid_masked"] = maskTail(li.WxID, 4)
	} else {
		out["logged_in"] = false
	}

	// 内存页可读量（健康检查的重要指标）
	var memStats runtime.MemStats
	runtime.ReadMemStats(&memStats)
	out["agent_rss_mb"] = memStats.Sys / (1 << 20)
	return out, nil
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat("/proc/" + itoa(int64(pid)))
	return err == nil
}

func maskTail(s string, n int) string {
	if len(s) <= n {
		return "***"
	}
	return "***" + s[len(s)-n:]
}

// ---- 联系人资料 ----

// ContactProfile 返回联系人完整资料。找不到就是 1404（不是空对象）。
func (b *Backend) ContactProfile(userID int64) (map[string]any, error) {
	b.mu.RLock()
	src := b.src
	ids := b.ids
	b.mu.RUnlock()
	if src == nil {
		return nil, errNotReady()
	}
	wxid := ""
	if ids != nil {
		wxid = ids.Lookup(userID)
	}
	if wxid == "" {
		return nil, onebot.ErrNoAbility
	}
	cs, err := src.Friends()
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		if c.UserName == wxid {
			return map[string]any{
				"user_id":  userID,
				"wxid":     c.UserName,
				"nickname": c.NickName,
				"remark":   c.Remark,
				"is_group": c.IsGroup,
			}, nil
		}
	}
	// 群也走这里（OneBot 的群在微信里也是"联系人"）
	gs, _ := src.Groups()
	for _, c := range gs {
		if c.UserName == wxid {
			return map[string]any{
				"user_id":  userID,
				"wxid":     c.UserName,
				"nickname": c.NickName,
				"is_group": true,
			}, nil
		}
	}
	return nil, onebot.ErrNoAbility
}

// ---- 群公告 ----
//
// 微信 Linux 4.1.1.7 的群公告不在本地 SQLite 的常规表里（实测未命中
// announcement 相关 schema），且读取/修改都必须走服务器接口。
// 因此这里如实返回 1404，而不是从内存里瞎猜一段文字。

func (b *Backend) GroupAnnouncement(groupID int64) (map[string]any, error) {
	return nil, onebot.ErrNoAbility
}

func (b *Backend) SetGroupAnnouncement(groupID int64, content string) error {
	return onebot.ErrNoAbility
}

// ---- 建群 ----
//
// 建群是纯服务端操作，没有发送通道就无法完成。

func (b *Backend) CreateGroup(userIDs []int64, name string) (map[string]any, error) {
	b.mu.RLock()
	snd := b.sender
	b.mu.RUnlock()
	if snd == nil {
		return nil, onebot.ErrNoAbility
	}
	// 能发文本不代表能建群：建群是独立的服务端接口。
	// 目前只有文本通道的骨架，扩展能力一律 1404。
	if _, ok := snd.(*MMojoSender); !ok {
		return nil, onebot.ErrNoAbility
	}
	// 发送通道已接通时的实现待补（需先解出 MMojo 请求体）。
	return nil, onebot.ErrNoAbility
}

// ---- 历史消息 ----

// ChatHistory 按会话拉取已扫描到的消息。
//
// 限制（必须诚实告知）：
//
//	只能返回**内存里已经加载**的页。微信没渲染过的历史不在内存里，
//	本实现无法凭空读取。这不是 bug，是内存路线的固有限制。
func (b *Backend) ChatHistory(chatID int64, limit int, offset int64) (map[string]any, error) {
	b.mu.RLock()
	src := b.src
	ids := b.ids
	b.mu.RUnlock()
	if src == nil {
		return nil, errNotReady()
	}
	wxid := ""
	if ids != nil {
		wxid = ids.Lookup(chatID)
	}
	if wxid == "" {
		// 反查失败时，退回用内存里出现过的会话名做 md5 匹配。
		// 目的：像 filehelper 这种不在联系人表里的系统会话也能拉历史。
		wxid = resolveByHash(src, chatID)
	}
	if wxid == "" {
		return nil, onebot.ErrNoAbility
	}

	// 用接口断言取全部消息：MemPageSource 和测试用 MemSource 都实现。
	ap, ok := src.(interface{ AllMessages() []Message })
	if !ok {
		return nil, onebot.ErrNoAbility
	}
	all := ap.AllMessages()
	// 按会话过滤（自己发的消息 Talker 是对方；别人发的是对方）
	var hit []Message
	for _, m := range all {
		if m.Talker == wxid {
			hit = append(hit, m)
		}
	}
	// 时间倒序（新的在前），与 OneBot 习惯一致
	sort.Slice(hit, func(i, j int) bool { return hit[i].CreateTime > hit[j].CreateTime })

	total := len(hit)
	start := int(offset)
	// 负 offset 必须夹到 0。
	//
	// 踩过：这里原来只挡了上界，没挡下界。offset=-1 时 start=-1，
	// 下一行 hit[-1:] 直接 panic（slice bounds out of range）。
	// 而且调用链是通的：actions 层 i64(p,"offset") 用 ParseInt，
	// 允许负号，所以这是**远程可触发**的进程崩溃。
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	page := hit[start:end]

	msgs := make([]map[string]any, 0, len(page))
	for _, m := range page {
		msgs = append(msgs, map[string]any{
			"message_id": m.SvrID,
			"time":       m.CreateTime,
			"talker":     m.Talker,
			"is_sender":  m.IsSender,
			"type":       int(m.Type),
			"sub_type":   m.SubType,
			// content 保留微信原始载荷（可回溯），text 是解析后的可读文本。
			// 只给 text 会丢信息（排障时看不到原文），只给 content 下游用不了。
			"content":     m.Content,
			"text":        rawTextOf(m),
			"sender_name": m.SenderName,
		})
	}
	return map[string]any{
		"chat_id":  chatID,
		"wxid":     wxid,
		"total":    total,
		"offset":   offset,
		"limit":    limit,
		"messages": msgs,
		// 诚实标出数据来源的边界
		"coverage": "仅内存中已加载的消息页；未渲染的历史不在内存里",
	}, nil
}

// ---- 媒体 ----

// Media 按消息 ID 返回媒体的本地路径（如果消息内容里带路径）。
//
// 微信的图片/语音在本地以加密的 .dat 存在 msg/attach 下，
// 路径通常不出现在消息表内容里（内容只带 md5/xml）。
// 因此当前实现只在内容里能解析出绝对路径时返回，否则 1404。
func (b *Backend) Media(messageID int64) (map[string]any, error) {
	b.mu.RLock()
	src := b.src
	b.mu.RUnlock()
	if src == nil {
		return nil, errNotReady()
	}
	ms, ok := src.(*MemPageSource)
	if !ok {
		return nil, onebot.ErrNoAbility
	}
	for _, m := range ms.AllMessages() {
		if m.SvrID != messageID {
			continue
		}
		// 内容里若出现看起来像路径的片段，返回它
		for _, field := range strings.Fields(m.Content) {
			if strings.HasPrefix(field, "/") && (strings.Contains(field, ".dat") ||
				strings.Contains(field, ".jpg") || strings.Contains(field, ".png") ||
				strings.Contains(field, ".mp4") || strings.Contains(field, ".silk")) {
				if _, err := os.Stat(field); err == nil {
					return map[string]any{
						"message_id": messageID,
						"path":       field,
						"exists":     true,
					}, nil
				}
			}
		}
		return nil, onebot.ErrNoAbility
	}
	return nil, onebot.ErrNoAbility
}

// ---- ID 反查 ----

// resolveByHash 用 FNV 哈希反查会话名。
//
// 适用场景：调用方给的是 oneID 算出的数字，但该会话没走
// GetFriendList/GetGroupList 注册进 IDMap（filehelper 等系统会话就是这样）。
// 只在内存里已有的 talker 集合中找，不做任何猜测。
func resolveByHash(src Source, id int64) string {
	// 用接口断言而不是写死 *MemPageSource：
	// 测试源（MemSource）也要能反查，否则单测覆盖不到这条路径。
	at, ok := src.(interface{ AllTalkers() []string })
	if !ok {
		return ""
	}
	for _, t := range at.AllTalkers() {
		if hashID(t) == id {
			return t
		}
	}
	return ""
}

// ResolveID 把 OneBot 数字 ID 还原成微信原始标识。
func (b *Backend) ResolveID(id int64) (map[string]any, error) {
	b.mu.RLock()
	ids := b.ids
	b.mu.RUnlock()
	if ids == nil {
		return nil, onebot.ErrNoAbility
	}
	wxid := ids.Lookup(id)
	if wxid == "" {
		return nil, onebot.ErrNoAbility
	}
	return map[string]any{
		"id":       id,
		"wxid":     wxid,
		"is_group": IsGroupTalker(wxid),
	}, nil
}

// AllMessages 返回当前已扫描的全部消息（供扩展 API 使用）。
func (m *MemPageSource) AllMessages() []Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Message, len(m.msgs))
	copy(out, m.msgs)
	return out
}

var _ = errors.New

// 编译期断言：Backend 必须满足扩展接口。
var _ onebot.ExtensionBackend = (*Backend)(nil)
