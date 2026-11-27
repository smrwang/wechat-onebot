package onebot

// OneBot v11 事件与响应类型（仅定义与微信侧对接需要的字段；未知字段由调用方按需扩展）

// RetCode 错误码约定（与 docs/01-limitations.md 一致）
const (
	RetOK          = 0
	RetAsync       = 1
	RetBadParam    = 100
	RetUnsupported = 102
	RetState       = 1400
	RetNotLogin    = 1403
	RetNoAbility   = 1404
	RetRateLimited = 1405
)

// APIResponse 是 /<action> 的统一响应体。
type APIResponse struct {
	Status  string `json:"status"`
	RetCode int    `json:"retcode"`
	Data    any    `json:"data"`
	Message string `json:"message,omitempty"`
}

func OK(data any) APIResponse { return APIResponse{"ok", RetOK, data, ""} }
func Async() APIResponse      { return APIResponse{"async", RetAsync, nil, ""} }
func Fail(code int, msg string) APIResponse {
	return APIResponse{"failed", code, nil, msg}
}

// Sender 是消息事件里的发送者信息。
type Sender struct {
	UserID   int64  `json:"user_id"`
	Nickname string `json:"nickname"`
	Card     string `json:"card,omitempty"`
	Role     string `json:"role,omitempty"` // owner/admin/member（微信侧仅群主/成员可识别）
}

// EventBase 是所有事件的公共字段。
type EventBase struct {
	Time     int64  `json:"time"`
	SelfID   int64  `json:"self_id"`
	PostType string `json:"post_type"`
}

// MessageEvent 覆盖 message.private / message.group。
type MessageEvent struct {
	EventBase
	MessageType string    `json:"message_type"` // private/group
	SubType     string    `json:"sub_type"`     // friend/group/temp
	MessageID   int32     `json:"message_id"`
	UserID      int64     `json:"user_id"`
	GroupID     int64     `json:"group_id,omitempty"`
	Message     []Segment `json:"message"`
	RawMessage  string    `json:"raw_message"`
	Font        int       `json:"font"`
	Sender      Sender    `json:"sender"`
	// 扩展字段（非标准，便于下游排障；不影响标准字段）
	WeChatSvrID string `json:"x_svr_id,omitempty"`
}

// NoticeEvent 覆盖 notice.*。
type NoticeEvent struct {
	EventBase
	NoticeType string `json:"notice_type"`
	SubType    string `json:"sub_type,omitempty"`
	UserID     int64  `json:"user_id,omitempty"`
	GroupID    int64  `json:"group_id,omitempty"`
	OperatorID int64  `json:"operator_id,omitempty"`
	MessageID  int32  `json:"message_id,omitempty"`
	TargetID   int64  `json:"target_id,omitempty"`
	File       any    `json:"file,omitempty"`
	Raw        string `json:"x_raw,omitempty"` // 系统消息原文（解析失败时保留，不丢数据）
}

// RequestEvent 覆盖 request.friend / request.group。
type RequestEvent struct {
	EventBase
	RequestType string `json:"request_type"`
	SubType     string `json:"sub_type,omitempty"`
	UserID      int64  `json:"user_id"`
	GroupID     int64  `json:"group_id,omitempty"`
	Comment     string `json:"comment"`
	Flag        string `json:"flag"`
}

// MetaEvent 覆盖 meta_event.lifecycle / heartbeat。
type MetaEvent struct {
	EventBase
	MetaEventType string  `json:"meta_event_type"`
	SubType       string  `json:"sub_type,omitempty"`
	Interval      int64   `json:"interval,omitempty"`
	Status        *Status `json:"status,omitempty"`
}

// Status 对应 get_status 的 data。
type Status struct {
	Online  bool   `json:"online"`
	Good    bool   `json:"good"`
	Backend string `json:"x_backend,omitempty"` // db / hook / degraded
	Reason  string `json:"x_reason,omitempty"`
}
