package onebot

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// 动作处理器签名：参数已归一化为 map[string]any，返回 data 或 error。
type handler func(p map[string]any) (any, error)

// 能力标记，用于生成"覆盖情况"报告（不实现的不静默，返回 1404）。
const (
	capOK       = "ok"
	capNoWeChat = "no-ability-on-wechat" // 微信侧无此能力 → 1404
	capTodo     = "not-implemented"      // 本实现暂未实现 → 1404（阶段进度，不冒充完成）
)

func (s *Server) actions() map[string]handler {
	b := s.backend
	return map[string]handler{
		// —— 消息 ——
		"send_msg": func(p map[string]any) (any, error) {
			segs, err := parseMsgParam(p)
			if err != nil {
				return nil, err
			}
			switch str(p, "message_type") {
			case "group":
				id, err := i64(p, "group_id")
				if err != nil {
					return nil, err
				}
				mid, err := b.SendGroup(id, segs)
				if err != nil {
					return nil, err
				}
				return map[string]any{"message_id": mid}, nil
			case "private", "":
				id, err := i64(p, "user_id")
				if err != nil {
					return nil, err
				}
				mid, err := b.SendPrivate(id, segs)
				if err != nil {
					return nil, err
				}
				return map[string]any{"message_id": mid}, nil
			default:
				// 非法的 message_type 是调用方拼错参数，不是服务端故障 → 100
				return nil, NewBadParam("message_type 只能是 private 或 group")
			}
		},
		"send_private_msg": func(p map[string]any) (any, error) {
			id, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			segs, err := parseMsgParam(p)
			if err != nil {
				return nil, err
			}
			mid, err := b.SendPrivate(id, segs)
			if err != nil {
				return nil, err
			}
			return map[string]any{"message_id": mid}, nil
		},
		"send_group_msg": func(p map[string]any) (any, error) {
			id, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			segs, err := parseMsgParam(p)
			if err != nil {
				return nil, err
			}
			mid, err := b.SendGroup(id, segs)
			if err != nil {
				return nil, err
			}
			return map[string]any{"message_id": mid}, nil
		},
		"delete_msg": func(p map[string]any) (any, error) {
			id, err := i64(p, "message_id")
			if err != nil {
				return nil, err
			}
			// 不能截 int32：微信 svr_id 是 64 位，截断后撤回的是另一条消息
			// （甚至撤回不到）。全链路统一 int64。
			return nil, b.DeleteMsg(id)
		},
		"get_msg": func(p map[string]any) (any, error) {
			id, err := i64(p, "message_id")
			if err != nil {
				return nil, err
			}
			// 注意：不能转 int32。微信的 server_id 是 64 位
			// （实测 4900767961925764233），截断后查不到任何东西。
			// OneBot v11 规范里 message_id 是 int32，但那是 QQ 的取值域；
			// 微信必须保留 64 位，这里用 int64 并如实返回。
			return b.GetMsg(id)
		},

		"get_group_msg_history": func(p map[string]any) (any, error) {
			gid, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			count := 20
			if v, err := i64(p, "count"); err == nil && v > 0 && v <= 200 {
				count = int(v)
			}
			seq, _ := i64(p, "message_seq")
			return b.GetGroupMsgHistory(gid, count, seq)
		},
		"get_friend_msg_history": func(p map[string]any) (any, error) {
			uid, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			count := 20
			if v, err := i64(p, "count"); err == nil && v > 0 && v <= 200 {
				count = int(v)
			}
			seq, _ := i64(p, "message_seq")
			return b.GetFriendMsgHistory(uid, count, seq)
		},

		// —— 账号/联系人 ——
		"get_login_info": func(p map[string]any) (any, error) {
			li, err := b.Login()
			if err != nil {
				return nil, err
			}
			return map[string]any{"user_id": li.UserID, "nickname": li.Nickname}, nil
		},
		"get_friend_list": func(p map[string]any) (any, error) { return b.FriendList() },
		"get_group_list":  func(p map[string]any) (any, error) { return b.GroupList() },
		"get_group_member_list": func(p map[string]any) (any, error) {
			id, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			return b.GroupMemberList(id)
		},

		// —— 本实现固定能力 ——
		"can_send_image": func(p map[string]any) (any, error) {
			return map[string]any{"yes": b.CanSendImage()}, nil
		},
		"can_send_record": func(p map[string]any) (any, error) {
			return map[string]any{"yes": b.CanSendRecord()}, nil
		},
		"get_status": func(p map[string]any) (any, error) {
			return map[string]any{"online": s.Status().Online, "good": s.Status().Good}, nil
		},
		"get_version_info": func(p map[string]any) (any, error) {
			return map[string]any{
				"app_name":         "wechat-onebot",
				"app_version":      Version,
				"protocol_version": "v11",
			}, nil
		},
		"clean_cache": func(p map[string]any) (any, error) { return nil, nil },
		"get_group_info": func(p map[string]any) (any, error) {
			id, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			return b.GroupInfo(id)
		},
		"get_group_member_info": func(p map[string]any) (any, error) {
			gid, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			uid, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			return b.GroupMemberInfo(gid, uid)
		},
		"get_stranger_info": func(p map[string]any) (any, error) {
			uid, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			return b.StrangerInfo(uid)
		},
		"get_forward_msg": func(p map[string]any) (any, error) {
			return b.GetForwardMsg(str(p, "id"))
		},
		"get_image": func(p map[string]any) (any, error) {
			return b.GetImage(str(p, "file"))
		},
		"get_record": func(p map[string]any) (any, error) {
			return b.GetRecord(str(p, "file"), str(p, "out_format"))
		},
		// get_credentials：OneBot v11 原文定义是"获取 QQ 相关 Cookie"。
		// 微信不是 HTTP-web 会话模型，没有 cookie / csrf_token 这类凭证，
		// 所以我们返回微信侧真正存在的等价物（wxid / uin / 昵称 / 数据后端），
		// 字段名保持 OneBot 习惯但内容如实反映微信语义，见 docs/01-limitations.md B 表。
		//
		// domain 参数（规范里用于指定要哪个域的 cookie）在微信侧没有对应概念：
		// 传了也不影响结果，但我们不忽略它——把它如实带回响应，避免调用方
		// 以为服务端把参数吃掉了。
		"get_credentials": func(p map[string]any) (any, error) {
			data, err := b.GetCredentials()
			if err != nil {
				return nil, err
			}
			out := map[string]any{}
			for k, v := range data {
				out[k] = v
			}
			if dom := str(p, "domain"); dom != "" {
				out["x_domain_ignored"] = dom
			}
			return out, nil
		},
		"set_group_kick": func(p map[string]any) (any, error) {
			gid, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			uid, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			return nil, b.SetGroupKick(gid, uid, boolVal(p, "reject_add_request"))
		},
		"set_group_admin": func(p map[string]any) (any, error) {
			gid, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			uid, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			return nil, b.SetGroupAdmin(gid, uid, boolVal(p, "enable"))
		},
		"set_group_card": func(p map[string]any) (any, error) {
			gid, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			uid, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			return nil, b.SetGroupCard(gid, uid, str(p, "card"))
		},
		"set_group_leave": func(p map[string]any) (any, error) {
			gid, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			return nil, b.SetGroupLeave(gid, boolVal(p, "is_dismiss"))
		},
		"set_friend_add_request": func(p map[string]any) (any, error) {
			return nil, b.SetFriendAddRequest(str(p, "flag"), boolVal(p, "approve"), str(p, "remark"))
		},
		"set_group_add_request": func(p map[string]any) (any, error) {
			return nil, b.SetGroupAddRequest(str(p, "flag"), str(p, "sub_type"),
				boolVal(p, "approve"), str(p, "reason"))
		},
		"set_restart": func(p map[string]any) (any, error) { return nil, nil },
		"restart":     func(p map[string]any) (any, error) { return nil, nil },
	}
}

// Version 由构建期注入（-ldflags "-X .../onebot.Version=..."）。
var Version = "dev"

// 微信侧无能力的 action（明确 1404，不静默）
//
// get_cookies / get_csrf_token 在这里是**永久**的，不是"还没实现"：
// 微信客户端不是 HTTP-web 会话，整个体系里不存在 cookie 与 csrf_token，
// 没有可返回的东西。真返回一个假值，客户端会拿它去发 HTTP 请求，
// 失败点会跑到更远的地方，排障成本更高。
// 需要身份标识请用 get_credentials（返回 wxid / uin）。
var noAbilityActions = map[string]bool{
	"send_like":               true,
	"set_group_ban":           true,
	"set_group_special_title": true,
	"get_cookies":             true,  // 微信无 cookie 概念（永久 1404）
	"get_csrf_token":          true,  // 同上：无 csrf 体系
	"set_group_add_request":   false, // 降级实现，见限制清单 B 表
}

// 尚未实现但会实现的 action（阶段进度，返回 1404 并注明 not-implemented）
// 目前没有"已登记但未实现"的 action（全部已接线）；保留该表以便后续新增能力时先登记。
var todoActions = map[string]bool{}

// Dispatch 执行一个 action。
func (s *Server) Dispatch(action string, p map[string]any) APIResponse {
	if action == "" {
		return Fail(RetBadParam, "empty action")
	}
	if noAbilityActions[action] {
		return Fail(RetNoAbility, "wechat has no such ability")
	}
	if todoActions[action] {
		return Fail(RetNoAbility, "not implemented yet (tracked in docs/01-limitations.md)")
	}
	if action == "set_restart" || action == "restart" {
		return Async() // 规范要求：重启类 API 返回 status=async
	}
	// 微信扩展动作：独立命名空间（wechat_ 前缀），与标准动作永不冲突。
	// 返回值统一包一层 {"wechat":true,"action":...,"data":...}，
	// 让调用方一眼分清"标准"与"扩展"。
	if strings.HasPrefix(action, "wechat_") {
		reg := extRegistry(s.extBackend)
		ext, ok := reg[action]
		if !ok {
			if extBackendMissing(s) {
				return Fail(RetNoAbility, "wechat extension unavailable: backend not connected")
			}
			return Fail(RetUnsupported, "unknown wechat extension: "+action)
		}
		data, err := ext.fn(p)
		if err != nil {
			return errToResponse(err)
		}
		return OK(wrapExt(action, data))
	}
	if action == "get_extended_actions" {
		return OK(ListExtensions(s.extBackend))
	}

	h, ok := s.actions()[action]
	if !ok {
		return Fail(RetUnsupported, "unknown action: "+action)
	}
	data, err := h(p)
	if err != nil {
		return errToResponse(err)
	}
	return OK(data)
}

func errToResponse(err error) APIResponse {
	switch {
	case err == nil:
		return OK(nil)
	case isRateLimited(err):
		// 限流/熔断：专门用 1405。下游看到它应当"退避重试"，
		// 而不是像 1400 那样改参数、像 1404 那样放弃。
		return Fail(RetRateLimited, err.Error())
	case isBadParam(err):
		// 参数问题必须在 1400 之前判定：它是"改参数重试"，1400 是"别重试"。
		return Fail(RetBadParam, err.Error())
	case isNoAbility(err):
		return Fail(RetNoAbility, err.Error())
	case isNotLogin(err):
		return Fail(RetNotLogin, err.Error())
	default:
		return Fail(RetState, err.Error())
	}
}

// RateLimitedError 是可被协议层识别的限流错误接口。
//
// 用接口而不是共享哨兵：限流逻辑在 wechat 包，协议层不该反向依赖它。
// 只要错误实现了这个方法，就能被认成 1405。
type RateLimitedError interface {
	error
	IsRateLimited() bool
}

// isRateLimited 判断错误是否属于限流/熔断。
func isRateLimited(err error) bool {
	var rl RateLimitedError
	return errors.As(err, &rl) && rl.IsRateLimited()
}

// extBackendMissing 判断扩展后端是否根本没有接入（用于区分 1404 的两种含义）。
func extBackendMissing(s *Server) bool { return s.extBackend == nil }

// 供 backend 实现使用的哨兵错误
var (
	errNotLogin = fmt.Errorf("not logged in")
)

// isBadParam 识别参数类错误。
//
// 除了本包的 ErrBadParam，微信实现层用文本哨兵（sentinel("bad parameter: ...")）
// 表达同一语义，它没有包装链，只能按前缀比对——所以两种形态都要认，
// 否则那些错误会继续落到 1400。
func isBadParam(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrBadParam) {
		return true
	}
	return strings.HasPrefix(err.Error(), "bad parameter")
}

func isNoAbility(err error) bool {
	return errors.Is(err, ErrNoAbility) || (err != nil && err.Error() == ErrNoAbility.Error())
}
func isNotLogin(err error) bool {
	return errors.Is(err, errNotLogin) || (err != nil && err.Error() == errNotLogin.Error())
}

// ---- 参数解析工具 ----

// parseMsgParam 支持 message 为字符串（CQ 码）或段数组（JSON）。
//
// auto_escape 语义（OneBot v11）：
//   - false/缺省：字符串形态按 CQ 码解析，段数组形态原样使用；
//   - true：整个 message 当**纯文本**，不做 CQ 码解析。这是客户端"我要发一段
//     字面的 [CQ:at,qq=1]"的唯一手段；不支持它的客户端只能自己转义，而转义表
//     一旦和服务端不一致就会发出畸形文本。
//
// 字符串类型不匹配（既不是 string 也不是段数组）是调用方错误 → 100。
func parseMsgParam(p map[string]any) ([]Segment, error) {
	raw, ok := p["message"]
	if !ok {
		return nil, NewBadParam("缺少 message 参数")
	}
	switch v := raw.(type) {
	case string:
		if boolVal(p, "auto_escape") {
			// 纯文本：整段作为一个 text 段，内部 CQ 码字面量原样保留
			return []Segment{Text(v)}, nil
		}
		return Split(v), nil
	case []any:
		out := make([]Segment, 0, len(v))
		for _, it := range v {
			m, ok := it.(map[string]any)
			if !ok {
				return nil, NewBadParam("message 段数组元素必须是对象")
			}
			seg := Segment{Type: str(m, "type"), Data: map[string]any{}}
			if seg.Type == "" {
				return nil, NewBadParam("message 段缺少 type")
			}
			if d, ok := m["data"].(map[string]any); ok {
				seg.Data = d
			}
			out = append(out, seg)
		}
		return out, nil
	case nil:
		return nil, NewBadParam("message 不能为 null")
	default:
		return nil, NewBadParam("message 必须是字符串或消息段数组")
	}
}

func str(p map[string]any, k string) string {
	if v, ok := p[k]; ok {
		switch x := v.(type) {
		case string:
			return x
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		case int64:
			return strconv.FormatInt(x, 10)
		}
	}
	return ""
}

// boolVal 解析布尔参数。
//
// 除 bool 外还接受字符串与数字：urlencoded/query 两种参数形态没有布尔类型，
// 客户端只能发 "true"/"1"，不认这些形态会让 auto_escape、enable 这类开关
// 在 GET 请求下静默失效（被当成 false），那是"看起来支持、实际不生效"的坑。
func boolVal(p map[string]any, k string) bool {
	switch v := p[k].(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on":
			return true
		}
		return false
	case float64:
		return v != 0
	case int64:
		return v != 0
	}
	return false
}

// i64 解析整型参数。
//
// 所有失败路径都包装 ErrBadParam：缺参/类型不符/字符串非法，都是调用方的
// 请求问题（100），不是服务端状态问题（1400）。区分这两者决定了客户端该
// 重试还是该改请求。
func i64(p map[string]any, k string) (int64, error) {
	v, ok := p[k]
	if !ok {
		return 0, NewBadParam("缺少参数 " + k)
	}
	switch x := v.(type) {
	case float64:
		// JSON 数字一律解成 float64；超过 2^53 的整数在这个类型里已经丢精度。
		// message_id 是 64 位（4.9e18），调用方应以字符串传入，这里给明确提示。
		if x != float64(int64(x)) {
			return 0, NewBadParam(k + " 不是整数")
		}
		return int64(x), nil
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			return 0, NewBadParam(k + " 不是合法整数: " + x)
		}
		return n, nil
	case nil:
		return 0, NewBadParam(k + " 不能为 null")
	}
	return 0, NewBadParam(k + " 类型不支持")
}
