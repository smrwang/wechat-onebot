package wechat

import (
	"sync"
)

// Source 是只读数据源（由 DB 解密实现，S2 接通后替换）。
//
// 约定：
//   - 任何"数据源不可用"都必须返回 ErrNotReady 系错误，绝不返回空切片冒充成功
//   - ReadNew 是事件驱动入口：inotify 触发后调用，返回自游标以来的新消息
type Source interface {
	// Ready 返回 nil 表示可以读；否则返回具体原因（ErrNoKey / ErrNotReady / ...）
	Ready() error

	// ReadNew 返回 (消息列表, 新游标, 错误)。游标必须由实现推进，调用方只保存。
	ReadNew(c Cursor, limit int) ([]Message, Cursor, error)

	// Login 返回当前登录账号信息。
	Login() (LoginInfo, error)

	// Friends / Groups / GroupMembers
	Friends() ([]Contact, error)
	Groups() ([]Contact, error)
	GroupMembers(groupID string) ([]Contact, error)

	// Sessions 返回会话列表（用于未读数与 notice.friend_add 的 diff 源）
	Sessions() ([]Session, error)
}

// Sender 是写入通道（由 Hook 实现，M3 接通后替换）。
type Sender interface {
	SendText(talker string, segs []Segment) (int64, error)
	Recall(svrID int64) error
	CanSendImage() bool
	CanSendRecord() bool
}

// LoginInfo 是微信登录信息。
type LoginInfo struct {
	WxID     string
	Nickname string
	UIN      int64
}

// MemSource 是**内存实现**，用于：
//   - 单元测试（构造确定的消息序列）
//   - 在 S2 未接通前做协议层联调（显式标记为 test 数据源，绝不冒充真实微信）
//
// 它会把 Ready() 返回 nil，因此 Backend 会认为"数据源可用"——所以生产代码
// 绝不能默认使用它（见 NewBackend 的注释）。
type MemSource struct {
	mu       sync.Mutex
	msgs     []Message
	cursor   Cursor
	login    LoginInfo
	friends  []Contact
	groups   []Contact
	members  map[string][]Contact
	sessions []Session
	readyErr error
}

func NewMemSource() *MemSource {
	return &MemSource{cursor: Cursor{Shard: "mem", WalSalt: 1}, members: map[string][]Contact{}}
}

// SetReadyErr 让测试可以模拟"数据源不可用"。
func (m *MemSource) SetReadyErr(err error) { m.mu.Lock(); m.readyErr = err; m.mu.Unlock() }

func (m *MemSource) Ready() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readyErr
}

// Append 追加一条消息（测试用）。
func (m *MemSource) Append(msg Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg.LocalID = int64(len(m.msgs) + 1)
	if msg.SvrID == 0 {
		msg.SvrID = msg.LocalID
	}
	m.msgs = append(m.msgs, msg)
}

func (m *MemSource) SetLogin(li LoginInfo)   { m.mu.Lock(); m.login = li; m.mu.Unlock() }
func (m *MemSource) SetFriends(c []Contact)  { m.mu.Lock(); m.friends = c; m.mu.Unlock() }
func (m *MemSource) SetGroups(c []Contact)   { m.mu.Lock(); m.groups = c; m.mu.Unlock() }
func (m *MemSource) SetSessions(s []Session) { m.mu.Lock(); m.sessions = s; m.mu.Unlock() }
func (m *MemSource) SetGroupMembers(g string, c []Contact) {
	m.mu.Lock()
	m.members[g] = c
	m.mu.Unlock()
}

func (m *MemSource) ReadNew(c Cursor, limit int) ([]Message, Cursor, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readyErr != nil {
		return nil, c, m.readyErr
	}
	if c.Shard != m.cursor.Shard || c.WalSalt != m.cursor.WalSalt {
		// WAL 周期变了：游标作废，从头（本例中即全部）重读
		c = Cursor{Shard: m.cursor.Shard, WalSalt: m.cursor.WalSalt}
	}
	var out []Message
	for _, msg := range m.msgs {
		if msg.LocalID > c.LocalID {
			out = append(out, msg)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	if len(out) > 0 {
		c.LocalID = out[len(out)-1].LocalID
	}
	return out, c, nil
}

func (m *MemSource) Login() (LoginInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readyErr != nil {
		return LoginInfo{}, m.readyErr
	}
	if m.login.WxID == "" {
		return LoginInfo{}, ErrNotReady
	}
	return m.login, nil
}

func (m *MemSource) Friends() ([]Contact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	return append([]Contact(nil), m.friends...), nil
}

func (m *MemSource) Groups() ([]Contact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	return append([]Contact(nil), m.groups...), nil
}

func (m *MemSource) GroupMembers(g string) ([]Contact, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	return append([]Contact(nil), m.members[g]...), nil
}

func (m *MemSource) Sessions() ([]Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	return append([]Session(nil), m.sessions...), nil
}

// AllTalkers 返回内存里出现过的所有会话名（去重）。
// 与 MemPageSource.AllTalkers 同语义，供 resolveByHash 反查 ID。
func (m *MemSource) AllTalkers() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]struct{}{}
	for i := range m.msgs {
		if t := m.msgs[i].Talker; t != "" {
			seen[t] = struct{}{}
		}
	}
	for _, c := range m.friends {
		if c.UserName != "" {
			seen[c.UserName] = struct{}{}
		}
	}
	for _, c := range m.groups {
		if c.UserName != "" {
			seen[c.UserName] = struct{}{}
		}
	}
	for _, s := range m.sessions {
		if s.Talker != "" {
			seen[s.Talker] = struct{}{}
		}
	}
	// 消息里出现过的 talker 也算（见 MemPageSource.AllTalkers 的说明：
	// filehelper 这类系统会话不在会话列表里，只能从消息反推）
	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	return out
}
