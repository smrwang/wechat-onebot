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
			switch str(p, "message_type") {
			case "group":
				id, err := i64(p, "group_id")
				if err != nil {
					return nil, err
				}
				mid, err := b.SendGroup(id, parseMsgParam(p))
				if err != nil {
					return nil, err
				}
				return map[string]any{"message_id": mid}, nil
			case "private", "":
				id, err := i64(p, "user_id")
				if err != nil {
					return nil, err
				}
				mid, err := b.SendPrivate(id, parseMsgParam(p))
				if err != nil {
					return nil, err
				}
				return map[string]any{"message_id": mid}, nil
			default:
				return nil, fmt.Errorf("bad message_type")
			}
		},
		"send_private_msg": func(p map[string]any) (any, error) {
			id, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			mid, err := b.SendPrivate(id, parseMsgParam(p))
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
			mid, err := b.SendGroup(id, parseMsgParam(p))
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
			return nil, b.DeleteMsg(int32(id))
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
		"get_credentials": func(p map[string]any) (any, error) { return b.GetCredentials() },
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
var noAbilityActions = map[string]bool{
	"send_like":               true,
	"set_group_ban":           true,
	"set_group_special_title": true,
	"get_cookies":             true,
	"get_csrf_token":          true,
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
	case isNoAbility(err):
		return Fail(RetNoAbility, err.Error())
	case isNotLogin(err):
		return Fail(RetNotLogin, err.Error())
	default:
		return Fail(RetState, err.Error())
	}
}

// extBackendMissing 判断扩展后端是否根本没有接入（用于区分 1404 的两种含义）。
func extBackendMissing(s *Server) bool { return s.extBackend == nil }

// 供 backend 实现使用的哨兵错误
var (
	errNotLogin = fmt.Errorf("not logged in")
)

func isNoAbility(err error) bool {
	return errors.Is(err, ErrNoAbility) || (err != nil && err.Error() == ErrNoAbility.Error())
}
func isNotLogin(err error) bool {
	return errors.Is(err, errNotLogin) || (err != nil && err.Error() == errNotLogin.Error())
}

// ---- 参数解析工具 ----

// parseMsgParam 支持 message 为字符串（CQ 码）或段数组（JSON）。
func parseMsgParam(p map[string]any) []Segment {
	switch v := p["message"].(type) {
	case string:
		return Split(v)
	case []any:
		out := make([]Segment, 0, len(v))
		for _, it := range v {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			seg := Segment{Type: str(m, "type"), Data: map[string]any{}}
			if d, ok := m["data"].(map[string]any); ok {
				seg.Data = d
			}
			out = append(out, seg)
		}
		return out
	case nil:
		return nil
	default:
		return nil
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

func boolVal(p map[string]any, k string) bool {
	switch v := p[k].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1" || v == "yes"
	case float64:
		return v != 0
	}
	return false
}

func i64(p map[string]any, k string) (int64, error) {
	v, ok := p[k]
	if !ok {
		return 0, fmt.Errorf("missing %s", k)
	}
	switch x := v.(type) {
	case float64:
		return int64(x), nil
	case int64:
		return x, nil
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("bad %s", k)
		}
		return n, nil
	}
	return 0, fmt.Errorf("bad %s", k)
}
