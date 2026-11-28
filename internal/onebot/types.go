package onebot

import "encoding/json"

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
//
// 字段约束（OneBot v11 §response）：
//   - status/retcode/data 恒出现；
//   - 调用方在请求里带了 echo 时，响应必须原样带回 echo——它是客户端关联
//     "这条响应属于哪个请求"的唯一依据，WS 并发请求下丢了 echo 客户端就没法
//     配对（会卡在等响应）。所以既不能省，也不能用 omitempty：echo 的取值
//     可能是 0/""/false/null，这些在 Go 里都是零值，omitempty 会把它吞掉。
//   - 成功时 message 键按规范可以省略，但很多客户端直接 resp["message"] 取用，
//     键消失会抛 KeyError。这里去掉 omitempty，成功时给空串，键恒存在。
type APIResponse struct {
	Status  string `json:"status"`
	RetCode int    `json:"retcode"`
	Data    any    `json:"data"`
	Message string `json:"message"`
	// Echo 是请求 echo 的原样回填。用 any 而不是 *string，是为了让 0 / false /
	// 数组这类非字符串 echo（部分 SDK 会发数字或对象）也能逐字节还原。
	//
	// 注意这里**不能**加 omitempty：Go 的 omitempty 把 nil 当空值丢弃，
	// 客户端显式发 "echo": null 时响应就会少一个键——而规范要求"带了就回"。
	// "请求没带 echo"这一情形改为序列化后从对象里删键，见 MarshalJSON。
	Echo any `json:"echo"`

	// echoSet 记录请求是否真的带了 echo。非导出字段不参与 json tag，
	// 但 encoding/json 只在同包内可见，MarshalJSON 可以读到它。
	echoSet bool
}

func OK(data any) APIResponse { return APIResponse{Status: "ok", RetCode: RetOK, Data: data} }
func Async() APIResponse      { return APIResponse{Status: "async", RetCode: RetAsync} }
func Fail(code int, msg string) APIResponse {
	return APIResponse{Status: "failed", RetCode: code, Message: msg}
}

// WithEcho 回填请求 echo；echo 不存在（键本身缺失）时不写该键。
//
// 为什么区分"缺失"与"值为 null"：规范只要求"带 echo 就回 echo"。如果客户端
// 根本没传，我们凭空补一个 "echo":null，严格校验响应体 schema 的客户端会
// 判定字段非法。
func (r APIResponse) WithEcho(echo any, present bool) APIResponse {
	if !present {
		return r
	}
	r.Echo = echo
	r.echoSet = true
	return r
}

// MarshalJSON 在未回填 echo 时省略该键，回填了（哪怕是 null）就保留。
//
// 用两阶段序列化而不是 omitempty + 指针，是因为 "echo": null 必须能原样出现，
// 而 nil 在 Go 里与"未设置"无法区分；多走一次 map 重建最简单也最不容易漏。
func (r APIResponse) MarshalJSON() ([]byte, error) {
	full, err := json.Marshal(struct {
		Status  string `json:"status"`
		RetCode int    `json:"retcode"`
		Data    any    `json:"data"`
		Message string `json:"message"`
		Echo    any    `json:"echo"`
	}{r.Status, r.RetCode, r.Data, r.Message, r.Echo})
	if err != nil {
		return nil, err
	}
	if r.echoSet {
		return full, nil
	}
	// 未回填：剔除 echo 键，让响应体与"从未有过这个字段"完全一致
	var m map[string]json.RawMessage
	if err := json.Unmarshal(full, &m); err != nil {
		return nil, err
	}
	delete(m, "echo")
	return json.Marshal(m)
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
	MessageType string `json:"message_type"` // private/group
	SubType     string `json:"sub_type"`     // friend/group/temp
	// MessageID 是 int64，**不是** OneBot 规范写的 int32。
	// 微信的 server_id 实测超过 int32 上限（4900767961925764233），
	// 用 int32 会截断成负数/无关值，客户端拿它删消息、查消息全部失效。
	// 规范里 int32 是照抄 QQ 的取值域，微信侧必须放宽。
	MessageID  int64     `json:"message_id"`
	UserID     int64     `json:"user_id"`
	GroupID    int64     `json:"group_id,omitempty"`
	Message    []Segment `json:"message"`
	RawMessage string    `json:"raw_message"`
	Font       int       `json:"font"`
	Sender     Sender    `json:"sender"`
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
	// MessageID 同理必须是 int64（撤回事件的 message_id 就是 64 位 server_id）。
	MessageID int64  `json:"message_id,omitempty"`
	TargetID  int64  `json:"target_id,omitempty"`
	File      any    `json:"file,omitempty"`
	Raw       string `json:"x_raw,omitempty"` // 系统消息原文（解析失败时保留，不丢数据）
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
