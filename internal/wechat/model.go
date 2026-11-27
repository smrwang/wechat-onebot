// Package wechat 提供微信侧数据源抽象与实现骨架。
//
// 分层（与 OneBot 协议层完全解耦）：
//
//	Source       —— 只读数据源（消息/会话/联系人），由 DB 解密实现
//	Sender       —— 写入通道（发送/撤回），由 Hook 实现
//	Backend      —— 组合两者，实现 onebot.Backend
//
// 当前状态：DB 读取层只定义模型与游标/去重逻辑（可单测），
// 真实 SQLCipher 读取器在 S2 接通后填入；未接通时一切返回明确的 NotReady 错误。
package wechat

import (
	"errors"
	"time"
)

// 数据源错误：必须明确，不允许静默返回空
var (
	ErrNotReady    = errors.New("wechat: datasource not ready (db not decrypted / not logged in)")
	ErrNoKey       = errors.New("wechat: wcdb key unavailable")
	ErrKeyRejected = errors.New("wechat: wcdb key rejected by hmac check")
	ErrSchema      = errors.New("wechat: unexpected db schema")
	ErrCursorGone  = errors.New("wechat: cursor invalidated (wal salt changed)")
	// ErrNoAbility 表示微信侧确实没有该能力（不是暂时故障），
	// OneBot 层必须翻译成 retcode 1404，绝不能当成成功。
	ErrNoAbility = errors.New("wechat: no such ability on this wechat build")
)

// MsgType 是微信消息类型的子集（只保留本项目需要判定的）。
type MsgType int

const (
	MsgText   MsgType = 1
	MsgImage  MsgType = 3
	MsgVoice  MsgType = 34
	MsgCard   MsgType = 42
	MsgVideo  MsgType = 43
	MsgEmoji  MsgType = 47
	MsgApp    MsgType = 49
	MsgSystem MsgType = 10000
	MsgRecall MsgType = 10002
)

// Message 是**微信侧**的消息模型（不是 OneBot 事件）。
// 字段命名对齐 WCDB 的 Msg_* 表，便于直接映射。
type Message struct {
	Shard      string // 分片名，如 message_0.db
	LocalID    int64  // localId（分片内自增）
	SvrID      int64  // serverId（跨端唯一，去重主键）
	Talker     string // wxid 或 xxx@chatroom
	IsSender   bool
	Type       MsgType
	SubType    int
	CreateTime int64
	Content    string
	// 解析产物（由 normalize 填充，原始 Content 保留以便回溯）
	Segments   []Segment
	SenderName string
	// RealSenderID 是消息表的 real_sender_id 列（Name2Id.rowid 外键）。
	// 用于判断消息由谁发出：等于本账号的 Name2Id rowid 即自己发的。
	RealSenderID int64
	// Unattributed 表示无法确定该消息属于哪个会话（内存页缺少 schema 绑定）。
	// 这类消息**不得**推送给 OneBot：宁可少推，不可错推。
	Unattributed bool
}

// Segment 是微信侧的原始消息段（与 OneBot 段解耦，转换在 normalize 层）。
type Segment struct {
	Kind string // text/image/voice/file/quote/at/forward/unknown
	Text string
	// 媒体
	Path string
	Size int64
	MD5  string
	// 引用
	QuoteSvrID int64
	QuoteText  string
	// at
	AtUsers []string
}

// Session 是会话条目。
type Session struct {
	Talker     string
	Nickname   string
	Unread     int
	LastMsgID  int64
	UpdateTime int64
}

// Contact 是联系人或群。
type Contact struct {
	UserName string
	NickName string
	Remark   string
	Avatar   string
	IsGroup  bool
	IsFriend bool
}

// DisplayName 返回展示名：备注 > 昵称 > wxid。
func (c Contact) DisplayName() string {
	switch {
	case c.Remark != "":
		return c.Remark
	case c.NickName != "":
		return c.NickName
	}
	return c.UserName
}

// Cursor 是分片读取游标：WAL salt + localId。
//
// 设计依据（docs/02 §3.4）：WAL 会被复用，salt 变化代表旧 frame 全部作废，
// 因此必须同时校验 salt，否则 checkpoint 后会把历史 frame 重放一遍（消息重复的头号原因）。
type Cursor struct {
	Shard   string
	WalSalt uint32
	LocalID int64
}

// Valid 判断两个游标是否属于同一 WAL 周期。
func (c Cursor) Valid(salt uint32) bool { return c.WalSalt == salt }

// Deduper 是消息去重器（svrID 为主键，内存 LRU）。
//
// 用途：DB 通道与（可选的）stn 通道同时开启时，同一条消息只能产生一个事件。
type Deduper struct {
	cap  int
	seen map[int64]struct{}
	ring []int64
	pos  int
}

func NewDeduper(capacity int) *Deduper {
	if capacity <= 0 {
		capacity = 20000
	}
	return &Deduper{cap: capacity, seen: make(map[int64]struct{}, capacity), ring: make([]int64, capacity)}
}

// FirstSeen 返回 true 表示这是第一次见到该 svrID（应当发事件）。
func (d *Deduper) FirstSeen(svrID int64) bool {
	if svrID == 0 {
		return true // 无 svrID 的消息不做去重（宁可重复也不丢）
	}
	if _, ok := d.seen[svrID]; ok {
		return false
	}
	if old := d.ring[d.pos]; old != 0 {
		delete(d.seen, old)
	}
	d.ring[d.pos] = svrID
	d.pos = (d.pos + 1) % d.cap
	d.seen[svrID] = struct{}{}
	return true
}

// Len 返回当前记录数（用于指标）。
func (d *Deduper) Len() int { return len(d.seen) }

// Now 便于测试注入时间。
var Now = func() time.Time { return time.Now() }
