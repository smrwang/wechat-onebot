package wechat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"wechat-onebot/internal/onebot"
)

// Backend 把微信侧的 Source + Sender 适配成 onebot.Backend。
//
// 关键设计：
//   - 协议层只看到 onebot.Backend 接口，完全不知道微信内部实现
//   - 数据源不可用时返回 1403（未登录），绝不返回空数据冒充成功
//   - 事件转译在本层完成（微信消息 → OneBot 事件），协议层只负责推送
type Backend struct {
	src    Source
	sender Sender
	selfID int64
	dedup  *Deduper
	ids    *IDMap

	mu      sync.RWMutex
	cursor  Cursor
	primes  bool   // 是否已完成冷启动游标对齐
	epoch   uint64 // 数据源世代号（换进程时重置游标）
	limiter *RateLimiter
	// cstore 持久化事件游标。为 nil 表示不落盘（测试/无状态模式）。
	cstore  *CursorStore
	login   LoginInfo
	lastErr error

	// 可选：事件出口（由上层注入，通常是 onebot.Server.PushEvent）
	emit func(any)
}

// NewBackend 构造 Backend。src 为 nil 时一切返回 ErrNotReady（等价 StubBackend）。
func NewBackend(src Source, sender Sender) *Backend {
	return &Backend{
		src: src, sender: sender,
		dedup: NewDeduper(20000), ids: NewIDMap(""),
		// 限流默认开启，参数走 docs/01-limitations.md 的承诺值。
		// 不给"关闭"开关：关掉它等于把账号直接推上去。
		limiter: NewRateLimiter(defaultPerMinute, defaultPerDay),
		// 默认不落盘；main 里按配置目录注入真实路径。
		cstore: NewCursorStore(""),
	}
}

// SetCursorStore 注入持久化游标存储（由 main 按配置目录创建）。
//
// 传 nil 或空路径都退化成"不落盘"，方便测试与无状态部署。
func (b *Backend) SetCursorStore(s *CursorStore) {
	b.mu.Lock()
	b.cstore = s
	b.mu.Unlock()
}

// CursorState 供 /wechat_get_client_status 观察游标持久化状态。
func (b *Backend) CursorState() map[string]any {
	b.mu.RLock()
	c := b.cursor
	cs := b.cstore
	b.mu.RUnlock()
	m := cs.Stats()
	m["current_shard"] = c.Shard
	m["current_local_id"] = c.LocalID
	return m
}

// SetIDMap 注入持久化映射表（由 main 在启动时按配置目录创建）。
func (b *Backend) SetIDMap(m *IDMap) {
	b.mu.Lock()
	if m != nil {
		b.ids = m
	}
	b.mu.Unlock()
}

// IDMap 返回当前映射表（供上层保存/反查）。
func (b *Backend) IDMap() *IDMap {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.ids
}

// oneID 把 wxid 转成稳定的 OneBot ID 并登记到映射表。
func (b *Backend) oneID(wxid string) int64 {
	if wxid == "" {
		return 0
	}
	b.mu.RLock()
	m := b.ids
	b.mu.RUnlock()
	if m == nil {
		return hashID(wxid)
	}
	return m.Record(wxid)
}

// SetEmitter 注入事件出口。
func (b *Backend) SetEmitter(fn func(any)) { b.mu.Lock(); b.emit = fn; b.mu.Unlock() }

// SetSelfID 设置 self_id（登录后由上层设置）。
func (b *Backend) SetSelfID(id int64) { b.mu.Lock(); b.selfID = id; b.mu.Unlock() }

func (b *Backend) SelfID() int64 { b.mu.RLock(); defer b.mu.RUnlock(); return b.selfID }

// ---- onebot.Backend 实现 ----

func (b *Backend) Login() (onebot.LoginInfo, error) {
	if b.src == nil {
		return onebot.LoginInfo{}, errNotReady()
	}
	li, err := b.src.Login()
	if err != nil {
		b.setErr(err)
		return onebot.LoginInfo{}, mapErr(err)
	}
	b.setErr(nil)
	b.mu.Lock()
	b.login = li
	b.mu.Unlock()
	uid := li.UIN
	if uid == 0 && li.WxID != "" {
		// 内存数据源拿不到 UIN，用 wxid 派生稳定的 user_id（同 hashID 规则）
		uid = b.oneID(li.WxID)
	}
	nick := li.Nickname
	if nick == "" {
		nick = li.WxID
	}
	return onebot.LoginInfo{UserID: uid, Nickname: nick}, nil
}

func (b *Backend) Status() onebot.Status {
	if b.src == nil {
		return onebot.Status{Online: false, Good: false, Backend: "none",
			Reason: "wechat datasource not configured"}
	}
	if err := b.src.Ready(); err != nil {
		return onebot.Status{Online: false, Good: false, Backend: "degraded",
			Reason: err.Error()}
	}
	b.mu.RLock()
	li := b.login
	b.mu.RUnlock()
	if li.WxID == "" {
		return onebot.Status{Online: false, Good: false, Backend: "db",
			Reason: "not logged in"}
	}
	return onebot.Status{Online: true, Good: true, Backend: "db"}
}

func (b *Backend) SendPrivate(userID int64, msg []onebot.Segment) (int64, error) {
	if b.sender == nil {
		return 0, errNoSender()
	}
	if err := b.gate(); err != nil {
		return 0, err
	}
	segs, err := toWeChatSegments(msg)
	if err != nil {
		return 0, err
	}
	mid, err := b.sender.SendText(itoa(userID), segs)
	b.settle(err)
	return mid, mapErr(err)
}

func (b *Backend) SendGroup(groupID int64, msg []onebot.Segment) (int64, error) {
	if b.sender == nil {
		return 0, errNoSender()
	}
	if err := b.gate(); err != nil {
		return 0, err
	}
	segs, err := toWeChatSegments(msg)
	if err != nil {
		return 0, err
	}
	mid, err := b.sender.SendText(itoa(groupID)+"@chatroom", segs)
	b.settle(err)
	return mid, mapErr(err)
}

// gate 是发送前的统一闸门：限流 + 抖动。
//
// docs/01-limitations.md E.2 承诺"20 msg/min、日上限 500、抖动、熔断"，
// 这层之前是空的（常量定义后零引用）。第三方客户端最容易触发的封禁
// 就是短时高频发送，所以这不是可选优化，是必需保护。
//
// 顺序上先判限流再抖动：被限流时不必白等抖动时间。
func (b *Backend) gate() error {
	if b.limiter == nil {
		return nil
	}
	if err := b.limiter.Acquire(); err != nil {
		return err
	}
	time.Sleep(b.limiter.Jitter())
	return nil
}

// settle 把发送结果反馈给限流器（成功清零，失败累计到熔断）。
func (b *Backend) settle(err error) {
	if b.limiter == nil {
		return
	}
	if err != nil {
		b.limiter.Failure()
		return
	}
	b.limiter.Success()
}

// RateLimitState 返回限流状态（供诊断接口展示）。
func (b *Backend) RateLimitState() map[string]any {
	b.mu.RLock()
	l := b.limiter
	b.mu.RUnlock()
	if l == nil {
		return map[string]any{"enabled": false}
	}
	st := l.State()
	st["enabled"] = true
	return st
}

func (b *Backend) DeleteMsg(messageID int64) error {
	if b.sender == nil {
		return errNoSender()
	}
	return mapErr(b.sender.Recall(messageID))
}

func (b *Backend) GetMsg(messageID int64) (map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	mp, ok := b.src.(*MemPageSource)
	if !ok {
		return nil, onebot.ErrNoAbility
	}
	// 按 server_id 找；找不到就按 local_id 找（客户端内部常用 local_id）。
	want := messageID
	for _, m := range mp.AllMessages() {
		if m.SvrID != want && m.LocalID != want {
			continue
		}
		ev, ok := b.ToEvent(m).(onebot.MessageEvent)
		if !ok {
			return nil, onebot.ErrNoAbility
		}
		return map[string]any{
			"message_id":    m.SvrID,
			"real_id":       m.SvrID,
			"message_type":  ev.MessageType,
			"time":          m.CreateTime,
			"sender":        map[string]any{"user_id": ev.Sender.UserID, "nickname": m.SenderName},
			"message":       ev.Message,
			"raw_message":   rawTextOf(m),
			"group_id":      ev.GroupID,
			"wechat_svr_id": itoa(m.SvrID),
		}, nil
	}
	// 内存里没有：未渲染的历史不在内存中（见限制清单）
	return nil, onebot.ErrNoAbility
}

func (b *Backend) FriendList() ([]map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	cs, err := b.src.Friends()
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]map[string]any, 0, len(cs))
	for _, c := range cs {
		out = append(out, map[string]any{"user_id": b.oneID(c.UserName), "nickname": c.NickName, "remark": c.Remark})
	}
	return out, nil
}

func (b *Backend) GroupList() ([]map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	cs, err := b.src.Groups()
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]map[string]any, 0, len(cs))
	for _, c := range cs {
		out = append(out, map[string]any{"group_id": b.oneID(c.UserName), "group_name": c.NickName})
	}
	return out, nil
}

func (b *Backend) GroupMemberList(groupID int64) ([]map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	// groupID 是 OneBot 数字 ID，必须先还原成原始群号。
	// 直接拼 "@chatroom" 会得到 "1174900261457983467@chatroom"，
	// 那是查不到的——真实群号是 49401336461。
	talker := b.talkerOf(groupID)
	if talker == "" {
		return nil, onebot.ErrNoAbility
	}
	cs, err := b.src.GroupMembers(talker)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]map[string]any, 0, len(cs))
	for _, c := range cs {
		out = append(out, map[string]any{"user_id": b.oneID(c.UserName), "nickname": c.NickName})
	}
	return out, nil
}

func (b *Backend) GroupMemberInfo(groupID, userID int64) (map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	cs, err := b.src.GroupMembers(itoa(groupID) + "@chatroom")
	if err != nil {
		return nil, mapErr(err)
	}
	// 先按 OneBot ID 反查 wxid（O(1)），失败再回退遍历。
	// 原实现 hashID(itoa(userID)) 是错的：userID 已经是哈希后的 ID，
	// 再哈希一次得到的是无关值，永远匹配不上。
	want := b.IDMap().Lookup(userID)
	for _, c := range cs {
		if c.UserName == want {
			return map[string]any{"user_id": userID, "nickname": c.NickName}, nil
		}
	}
	return nil, onebot.ErrNoAbility
}

func (b *Backend) GroupInfo(groupID int64) (map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	cs, err := b.src.Groups()
	if err != nil {
		return nil, mapErr(err)
	}
	want := b.IDMap().Lookup(groupID)
	for _, c := range cs {
		if c.UserName == want {
			return map[string]any{"group_id": groupID, "group_name": c.NickName}, nil
		}
	}
	return nil, onebot.ErrNoAbility
}

func (b *Backend) StrangerInfo(userID int64) (map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	talker := b.talkerOf(userID)
	if talker == "" {
		return nil, onebot.ErrNoAbility
	}
	// 微信不向非好友返回资料，但**本地库里有的就能给**：
	// 好友、群成员、系统会话都可能在联系人表里。
	// 查不到才返回 1404（见 docs 限制清单）。
	cs, err := b.src.Friends()
	if err != nil {
		return nil, mapErr(err)
	}
	for _, c := range cs {
		if c.UserName == talker {
			return map[string]any{
				"user_id":  userID,
				"nickname": c.NickName,
				"sex":      "unknown",
				"age":      0,
				"remark":   c.Remark,
			}, nil
		}
	}
	return nil, onebot.ErrNoAbility
}

func (b *Backend) SetGroupKick(groupID, userID int64, rejectAdd bool) error {
	if b.sender == nil {
		return errNoSender()
	}
	return onebot.ErrNoAbility
}
func (b *Backend) SetGroupAdmin(groupID, userID int64, enable bool) error {
	if b.sender == nil {
		return errNoSender()
	}
	return onebot.ErrNoAbility
}
func (b *Backend) SetGroupCard(groupID, userID int64, card string) error {
	if b.sender == nil {
		return errNoSender()
	}
	return onebot.ErrNoAbility
}
func (b *Backend) SetGroupLeave(groupID int64, dismiss bool) error {
	if b.sender == nil {
		return errNoSender()
	}
	return onebot.ErrNoAbility
}
func (b *Backend) SetFriendAddRequest(flag string, approve bool, remark string) error {
	if b.sender == nil {
		return errNoSender()
	}
	return onebot.ErrNoAbility
}
func (b *Backend) SetGroupAddRequest(flag, subType string, approve bool, reason string) error {
	if b.sender == nil {
		return errNoSender()
	}
	return onebot.ErrNoAbility
}
func (b *Backend) GetForwardMsg(id string) ([]map[string]any, error) {
	return nil, onebot.ErrNoAbility
}
func (b *Backend) GetImage(file string) (map[string]any, error) {
	return nil, onebot.ErrNoAbility
}
func (b *Backend) GetRecord(file, outFormat string) (map[string]any, error) {
	return nil, onebot.ErrNoAbility
}
func (b *Backend) GetCredentials() (map[string]any, error) {
	if b.src == nil {
		return nil, errNotReady()
	}
	li, err := b.src.Login()
	if err != nil {
		return nil, mapErr(err)
	}
	// 微信没有 cookie/csrf 体系：返回自有语义字段（见限制清单 B 表）
	return map[string]any{
		"wxid":      li.WxID,
		"uin":       li.UIN,
		"nickname":  li.Nickname,
		"x_backend": "db",
	}, nil
}

func (b *Backend) CanSendImage() bool  { return b.sender != nil && b.sender.CanSendImage() }
func (b *Backend) CanSendRecord() bool { return b.sender != nil && b.sender.CanSendRecord() }

// ---- 事件泵 ----

// Pump 持续从数据源读取新消息并转成 OneBot 事件推送。
//
// 事件驱动：调用方用 inotify 触发，或（测试中）用 ticker。
// 这里不内置轮询，避免违反"空闲 CPU≈0"。
func (b *Backend) Pump(ctx context.Context) error {
	if b.src == nil {
		return errNotReady()
	}
	if err := b.src.Ready(); err != nil {
		return mapErr(err)
	}
	b.mu.RLock()
	cur, primed, seenEpoch := b.cursor, b.primes, b.epoch
	b.mu.RUnlock()

	// 数据源换进程了（微信重启 / 换号）→ 旧游标作废，重新对齐。
	//
	// 踩过：retarget() 清空了快照，但这里的 cursor 还留着旧 local_id。
	// 新进程的 local_id 从头开始，比旧游标小，ReadNew 的
	// `LocalID > c.LocalID` 永远不成立 —— 新消息**永久丢失**，
	// 而且 /health 一片绿，从外部完全看不出来。
	// 对齐方式和冷启动一致：推到当前最大值，只推之后新增的。
	if mp, ok := b.src.(*MemPageSource); ok {
		if e := mp.Epoch(); e != seenEpoch {
			b.mu.Lock()
			b.epoch = e
			b.cursor = Cursor{Shard: "mem", WalSalt: 1, LocalID: maxLocalIDOf(mp)}
			b.mu.Unlock()
			log.Printf("[onebot] 数据源世代变更 epoch=%d，事件游标已重置", e)
			return nil
		}
	}

	// 冷启动：第一次 Pump 时，内存里的消息全是**历史**，不是新事件。
	// 不做这一步，容器/进程一重启就会把整个快照重放一遍
	// （实测：重连后立刻吐出 3 条几天前的腾讯新闻推送）。
	// 这里把游标推到当前最大值，之后只推真正新增的。
	if !primed {
		b.mu.Lock()
		b.primes = true
		// 只对内存页源做对齐：它的快照里天然带着全部历史。
		// MemSource（测试/模拟源）的语义是"Append 的就是新消息"，
		// 对它对齐会把刚追加的消息一起丢掉。
		if mp, ok := b.src.(*MemPageSource); ok {
			// 优先接续磁盘游标 —— 这是"重启不漏消息"的关键。
			//
			// 不加这一步的话，每次重启都会把游标推到快照最大值，
			// 于是**适配器停机期间产生的新消息被永久跳过**：
			// 它们的 local_id 已经小于新算出的初始值。
			// 这在使用者看来是"消息随机丢失"，且 /health 全绿。
			if saved, ok := b.cstore.Load(); ok && saved.LocalID > 0 {
				cur = saved
				b.cursor = cur
				b.mu.Unlock()
				log.Printf("[onebot] 接续磁盘游标 shard=%s local_id=%d", saved.Shard, saved.LocalID)
				return nil
			}
			cur = Cursor{Shard: "mem", WalSalt: 1, LocalID: maxLocalIDOf(mp)}
			b.cursor = cur
			b.mu.Unlock()
			return nil
		}
		b.mu.Unlock()
	}

	msgs, newCur, err := b.src.ReadNew(cur, 200)
	if err != nil {
		return mapErr(err)
	}
	b.mu.Lock()
	b.cursor = newCur
	emit := b.emit
	b.mu.Unlock()
	// 落盘时机：ReadNew 成功返回之后。
	// 失败路径上不会走到这里，所以"读取失败不得推进游标"自然成立。
	b.cstore.Save(newCur)

	for _, m := range msgs {
		if !b.dedup.FirstSeen(m.SvrID) {
			continue
		}
		ev := b.ToEvent(m)
		if ev == nil {
			continue
		}
		if emit != nil {
			emit(ev)
		}
	}
	return nil
}

// ToEvent 把微信消息转换成 OneBot 事件（nil 表示不产生事件，例如自己发的）。
func (b *Backend) ToEvent(m Message) any {
	segs, notice, ok := Normalize(m)
	selfID := b.SelfID()

	// 自己发的消息：只更新索引，不产生 message 事件（防回声）
	if m.IsSender && notice == "" {
		return nil
	}

	base := onebot.EventBase{Time: m.CreateTime, SelfID: selfID, PostType: "message"}

	if notice != "" {
		op, target := SystemActors(m.Content)
		return onebot.NoticeEvent{
			EventBase:  onebot.EventBase{Time: m.CreateTime, SelfID: selfID, PostType: "notice"},
			NoticeType: notice,
			UserID:     b.oneID(target),
			GroupID:    b.oneID(m.Talker),
			OperatorID: b.oneID(op),
			Raw:        m.Content, // 解析失败也保留原文，不丢数据
		}
	}

	if !ok && len(segs) == 0 {
		return nil
	}

	obSegs := make([]onebot.Segment, 0, len(segs))
	for _, s := range segs {
		obSegs = append(obSegs, toOneBotSegment(s))
	}

	// 群消息的 UserID 必须是**发送者**，不是群号（OneBot v11 要求）。
	// 群号放 GroupID。私聊时两者相同。
	senderTalker := m.Talker
	if IsGroupTalker(m.Talker) && m.SenderName != "" {
		senderTalker = m.SenderName
	}
	ev := onebot.MessageEvent{
		EventBase:   base,
		MessageID:   m.SvrID,
		UserID:      b.oneID(senderTalker),
		Message:     obSegs,
		RawMessage:  onebot.String(obSegs),
		Font:        0,
		Sender:      onebot.Sender{UserID: b.oneID(senderTalker), Nickname: m.SenderName},
		WeChatSvrID: itoa(m.SvrID),
	}
	if IsGroupTalker(m.Talker) {
		ev.MessageType = "group"
		ev.SubType = "normal"
		ev.GroupID = b.oneID(m.Talker)
	} else {
		ev.MessageType = "private"
		ev.SubType = "friend"
	}
	return ev
}

// ---- 辅助 ----

// hashID 把 wxid 稳定映射成 int64（OneBot 的 id 是数字）。
// 用 FNV-1a 64 后取低 62 位，保证正数且稳定。
// talkerOf 把 OneBot 数字 ID 还原成微信原始标识。
// 先查 IDMap；查不到时按哈希在内存已有会话里反查（与 ChatHistory 一致）。
func (b *Backend) talkerOf(id int64) string {
	b.mu.RLock()
	m, src := b.ids, b.src
	b.mu.RUnlock()
	if m != nil {
		if t := m.Lookup(id); t != "" {
			return t
		}
	}
	return resolveByHash(src, id)
}

func hashID(s string) int64 {
	if s == "" {
		return 0
	}
	var h uint64 = 1469598103934665603
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return int64(h & 0x3FFFFFFFFFFFFFFF)
}

func toWeChatSegments(in []onebot.Segment) ([]Segment, error) {
	out := make([]Segment, 0, len(in))
	for _, s := range in {
		switch s.Type {
		case "text":
			t, _ := s.Data["text"].(string)
			out = append(out, Segment{Kind: "text", Text: t})
		case "image":
			f, _ := s.Data["file"].(string)
			out = append(out, Segment{Kind: "image", Path: f})
		case "record":
			f, _ := s.Data["file"].(string)
			out = append(out, Segment{Kind: "voice", Path: f})
		case "at":
			q, _ := s.Data["qq"].(string)
			out = append(out, Segment{Kind: "at", AtUsers: []string{q}})
		case "reply":
			id, _ := s.Data["id"].(string)
			out = append(out, Segment{Kind: "quote", Text: id})
		case "face":
			out = append(out, Segment{Kind: "face"})
		case "file":
			n, _ := s.Data["name"].(string)
			out = append(out, Segment{Kind: "file", Text: n})
		default:
			return nil, errors.New("unsupported segment type: " + s.Type)
		}
	}
	return out, nil
}

func toOneBotSegment(s Segment) onebot.Segment {
	switch s.Kind {
	case "text":
		return onebot.Text(s.Text)
	case "image":
		return onebot.Image(s.Path)
	case "voice":
		return onebot.Record(s.Path)
	case "video":
		// 视频与图片同构：Path 里放 cdnvideourl，客户端自己下载。
		// 之前没有这一支，视频消息会被 default 降级成空 text 段，
		// 下游看到的是"一条消息但内容为空"——比直接报错更难排查。
		return onebot.Video(s.Path)
	case "forward":
		// 合并转发：微信侧内容是 <recorditem> 整块 XML 的标题，
		// 真正的条目要靠 get_forward_msg(id) 再拉，所以这里给 id 段，
		// 让客户端知道"这是一条合并转发"并拿到入口。
		return onebot.Forward(s.Text)
	case "face":
		return onebot.Face(s.Text)
	case "file":
		return onebot.File(s.Text, s.Path)
	case "quote":
		return onebot.Reply(itoa(s.QuoteSvrID))
	case "at":
		if len(s.AtUsers) > 0 {
			return onebot.At(s.AtUsers[0])
		}
		return onebot.Text("")
	default:
		return onebot.Text(s.Text)
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// 错误映射：把 wechat 层错误翻成 OneBot 语义
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotReady), errors.Is(err, ErrNoKey), errors.Is(err, ErrKeyRejected):
		return errNotReady()
	case errors.Is(err, ErrNoAbility):
		return errNoSender()
	// 限流错误必须原样上抛：协议层要据此返回 1405，
	// 让下游"等一会再试"，而不是当成 1400（改参数）或 1404（无能力）。
	case errors.As(err, new(*ErrRateLimited)):
		return err
	case errors.Is(err, ErrSchema):
		// 用 onebot.ErrBadParam 包装，协议层才能用 errors.Is 认出这是参数问题
		// （100）；仅靠 "bad parameter" 文本前缀也能匹配，但包装链更稳，
		// 不会因为将来改文案就悄悄退回 1400。
		return fmt.Errorf("%w: %v", onebot.ErrBadParam, err)
	default:
		return err
	}
}

func (b *Backend) setErr(err error) { b.mu.Lock(); b.lastErr = err; b.mu.Unlock() }

// LastErr 供健康检查使用。
func (b *Backend) LastErr() error { b.mu.RLock(); defer b.mu.RUnlock(); return b.lastErr }

// 与 onebot 包共享的哨兵错误（通过文本比较，避免循环依赖）
type sentinel string

func (s sentinel) Error() string { return string(s) }

func errNotReady() error { return sentinel("not logged in") }
func errNoSender() error { return onebot.ErrNoAbility }

// WaitPump 在 ctx 结束前按固定间隔调用 Pump（仅用于测试/无 inotify 场景）。
func (b *Backend) WaitPump(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = b.Pump(ctx)
		}
	}
}

// ---- 历史消息（OneBot v11 扩展动作）----

// GetGroupMsgHistory 拉取群历史消息。
//
// 与 wechat_get_chat_history 同一个数据源，区别只在返回结构：
// 这里返回 OneBot 的 MessageEvent 数组，可直接喂给框架的消息链。
func (b *Backend) GetGroupMsgHistory(groupID int64, count int, messageSeq int64) ([]map[string]any, error) {
	return b.msgHistory(groupID, count, messageSeq, true)
}

// GetFriendMsgHistory 拉取好友历史消息。
func (b *Backend) GetFriendMsgHistory(userID int64, count int, messageSeq int64) ([]map[string]any, error) {
	return b.msgHistory(userID, count, messageSeq, false)
}

func (b *Backend) msgHistory(id int64, count int, messageSeq int64, wantGroup bool) ([]map[string]any, error) {
	b.mu.RLock()
	src := b.src
	ids := b.ids
	b.mu.RUnlock()
	if src == nil {
		return nil, errNotReady()
	}
	wxid := ""
	if ids != nil {
		wxid = ids.Lookup(id)
	}
	if wxid == "" {
		return nil, onebot.ErrNoAbility
	}
	// 类型校验：群历史必须给群 id，好友历史必须给个人 id
	if IsGroupTalker(wxid) != wantGroup {
		return nil, onebot.ErrNoAbility
	}

	ms, ok := src.(*MemPageSource)
	if !ok {
		return nil, onebot.ErrNoAbility
	}
	all := ms.AllMessages()
	out := make([]map[string]any, 0, count)
	// 倒序（新的在前），与 OneBot 习惯一致
	for i := len(all) - 1; i >= 0 && len(out) < count; i-- {
		m := all[i]
		if m.Talker != wxid || m.Unattributed {
			continue
		}
		// message_seq 分页：跳过比给定 seq 更新的（用于"往前翻"）
		if messageSeq > 0 && m.SvrID >= messageSeq {
			continue
		}
		out = append(out, map[string]any{
			"message_id": m.SvrID,
			"time":       m.CreateTime,
			"message_type": func() string {
				if wantGroup {
					return "group"
				}
				return "private"
			}(),
			"sender":      map[string]any{"user_id": b.oneID(senderTalkerOf(m)), "nickname": m.SenderName},
			"raw_message": rawTextOf(m),
			"self_id":     b.SelfID(),
		})
	}
	return out, nil
}

// rawTextOf 把规范化后的段落拼成人类可读的 raw_message。
//
// 为什么要它：m.Content 是微信原始载荷，appmsg/emoji 都是整段 XML，
// 直接丢给下游等于没解析。这里优先用 Normalize 的产物，
// 只有在没解析出任何文本段时才退回原文（保证不丢信息）。
func rawTextOf(m Message) string {
	if len(m.Segments) == 0 {
		return m.Content
	}
	var b strings.Builder
	for _, s := range m.Segments {
		switch s.Kind {
		case "text":
			b.WriteString(s.Text)
		case "face":
			b.WriteString("[表情]")
		case "image":
			b.WriteString("[图片]")
		case "voice":
			b.WriteString("[语音]")
		case "video":
			b.WriteString("[视频]")
		case "file":
			b.WriteString("[文件]")
			if s.Text != "" {
				b.WriteString(" " + s.Text)
			}
		case "quote":
			b.WriteString("[引用]")
		case "forward":
			b.WriteString("[聊天记录]")
		default:
			b.WriteString(s.Text)
		}
	}
	out := b.String()
	if out == "" {
		return m.Content
	}
	return out
}

// maxLocalIDOf 返回快照里最大的 local_id（冷启动游标用）。
func maxLocalIDOf(mp *MemPageSource) int64 {
	var max int64
	for _, m := range mp.AllMessages() {
		if m.LocalID > max {
			max = m.LocalID
		}
	}
	return max
}

// senderTalkerOf 取消息的真实发送者：群消息是正文前缀里的 wxid，
// 私聊就是会话本身。
func senderTalkerOf(m Message) string {
	if IsGroupTalker(m.Talker) && m.SenderName != "" {
		return m.SenderName
	}
	return m.Talker
}
