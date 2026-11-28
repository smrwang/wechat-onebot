package onebot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// 项目扩展错误码（非 OneBot v11 官方标准，明确标注避免冒充）：
//
//	1405 = 本实现自定的"触发限速/熔断中"
//
// 官方标准中 1xx/4xx 之外的取值由实现自行定义，这里沿用社区常见约定并标注为扩展。
const (
	RetExtensionRateLimited = 1405 // 项目扩展：本地限速/熔断
)

// ErrNoAbility 表示微信侧无此能力（对应 1404）。
var ErrNoAbility = errors.New("no ability on wechat side")

// ErrBadParam 表示"调用方给的参数不合法"（对应 100）。
//
// 为什么要单独的哨兵：参数解析函数散落在协议层（i64/i64Slice/字符串校验）
// 与微信实现层（sender 的 schema 校验），如果各自 fmt.Errorf 出来一个普通
// error，errToResponse 只能把它当"未知故障"落到 1400。100 与 1400 对客户端
// 是完全不同的处置：100 是"我拼错了请求，改参数重试"，1400 是"服务端状态
// 不对，别重试"。所以凡是"参数问题"都必须能被识别出来。
var ErrBadParam = errors.New("bad parameter")

// NewBadParam 构造带上下文的参数错误，保持 errors.Is(err, ErrBadParam) 成立。
func NewBadParam(msg string) error { return fmt.Errorf("%w: %s", ErrBadParam, msg) }

// LoginInfo 对应 get_login_info。
type LoginInfo struct {
	UserID   int64  `json:"user_id"`
	Nickname string `json:"nickname"`
}

// Backend 是"微信接入层"的最小抽象。
//
// 关键约束（设计文档 §5）：协议层不得直接依赖微信内部实现（数据库/内存/Hook）。
// 所有微信能力都通过这个接口暴露，实现可以是 DB 读取、Hook 注入或两者组合。
type Backend interface {
	Login() (LoginInfo, error)
	Status() Status

	SendPrivate(userID int64, msg []Segment) (int64, error)
	SendGroup(groupID int64, msg []Segment) (int64, error)

	DeleteMsg(messageID int64) error
	GetMsg(messageID int64) (map[string]any, error)
	// GetGroupMsgHistory / GetFriendMsgHistory 是 OneBot v11 go-cqhttp
	// 扩展的标准动作名（官方 spec 里存在，但属"扩展动作"档）。
	GetGroupMsgHistory(groupID int64, count int, messageSeq int64) ([]map[string]any, error)
	GetFriendMsgHistory(userID int64, count int, messageSeq int64) ([]map[string]any, error)

	FriendList() ([]map[string]any, error)
	GroupList() ([]map[string]any, error)
	GroupMemberList(groupID int64) ([]map[string]any, error)
	GroupMemberInfo(groupID, userID int64) (map[string]any, error)
	GroupInfo(groupID int64) (map[string]any, error)
	StrangerInfo(userID int64) (map[string]any, error)

	// 群管理（微信侧部分能力缺失，实现返回 ErrNoAbility）
	SetGroupKick(groupID, userID int64, rejectAdd bool) error
	SetGroupAdmin(groupID, userID int64, enable bool) error
	SetGroupCard(groupID, userID int64, card string) error
	SetGroupLeave(groupID int64, dismiss bool) error
	SetFriendAddRequest(flag string, approve bool, remark string) error
	SetGroupAddRequest(flag, subType string, approve bool, reason string) error

	// 消息能力
	GetForwardMsg(id string) ([]map[string]any, error)
	GetImage(file string) (map[string]any, error)
	GetRecord(file string, outFormat string) (map[string]any, error)
	GetCredentials() (map[string]any, error)

	CanSendImage() bool
	CanSendRecord() bool
}

// Server 是 OneBot v11 的服务端（HTTP API + 反向 WS 客户端）。
// Pumpable 是可选能力：Backend 若支持主动泵事件，Server 会周期性调用它。
// 协议层不认识微信内部实现，只依赖这个最小契约。
type Pumpable interface {
	Pump(ctx context.Context) error
	SetEmitter(fn func(any))
}

type Server struct {
	cfg     Config
	backend Backend
	// extBackend 提供微信扩展能力（朋友圈/收藏/群公告等）。
	// 与 backend 分开：标准协议层不该知道微信特有概念。
	// 为 nil 时所有 wechat_* 动作返回 1404。
	extBackend ExtensionBackend

	mu       sync.RWMutex
	events   []*wsClient // 事件推送连接（event / universal 角色）
	started  time.Time
	heartSeq atomic.Int64

	closing atomic.Bool
}

// Config 是协议层配置（与微信层无关）。
type Config struct {
	SelfID      int64
	AccessToken string
	HTTPAddr    string   // 例如 127.0.0.1:5700
	WSURLs      []string // 反向 WS 地址（可为空=只跑 HTTP）
	WSRole      string   // api / event / universal
	HeartbeatMS int64
	RecvBuf     int
}

func New(cfg Config, b Backend) *Server {
	if cfg.WSRole == "" {
		cfg.WSRole = "universal"
	}
	if cfg.HeartbeatMS <= 0 {
		cfg.HeartbeatMS = 5000
	}
	return &Server{cfg: cfg, backend: b, started: time.Now()}
}

// SetExtensionBackend 注入微信扩展能力提供方。
func (s *Server) SetExtensionBackend(eb ExtensionBackend) {
	s.mu.Lock()
	s.extBackend = eb
	s.mu.Unlock()
}

// Status 汇总运行态（供 get_status / 健康检查使用）。
func (s *Server) Status() Status {
	st := s.backend.Status()
	s.mu.RLock()
	n := len(s.events)
	s.mu.RUnlock()
	if n == 0 && st.Backend == "" {
		st.Backend = "no-ws-client"
	}
	return st
}

// Uptime 返回运行时长（秒）。
func (s *Server) Uptime() int64 { return int64(time.Since(s.started).Seconds()) }
