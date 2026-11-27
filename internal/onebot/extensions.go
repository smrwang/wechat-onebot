package onebot

import (
	"errors"
	"sort"
	"strconv"
)

// 微信扩展动作（非 OneBot v11 标准）。
//
// 命名约定：全部以 wechat_ 前缀，与标准动作永不冲突。
// 返回值一律包一层 {"wechat": true, "action": ..., "data": ...}，
// 让调用方一眼能分清"这是扩展"。
//
// 为什么必须分离：
//
//	标准动作的语义由 OneBot v11 定义，改了就破坏兼容；
//	微信侧能力（朋友圈/收藏/群公告/客户端状态）没有标准动作，
//	硬塞进标准名字会让客户端误判。所以走独立命名空间。
const (
	// ExtRetBadSource 数据源不可用（未登录 / 内存页没加载）
	ExtRetBadSource = 1403
	// ExtRetNoAbility 当前微信版本不支持该能力
	ExtRetNoAbility = 1404
	// ExtRetBadParam 参数错误
	ExtRetBadParam = 100
)

// Extension 是扩展动作的实现约定。
// 返回 (data, nil) 表示成功；返回 error 时由 dispatch 映射成 retcode。
type Extension func(p map[string]any) (any, error)

// ExtensionBackend 是微信扩展能力的提供方。
// 与 Backend 分开，是因为标准协议层不该知道微信特有概念。
type ExtensionBackend interface {
	// 客户端/账号
	ClientStatus() (map[string]any, error)
	ContactProfile(userID int64) (map[string]any, error)

	// 群
	GroupAnnouncement(groupID int64) (map[string]any, error)
	SetGroupAnnouncement(groupID int64, content string) error
	CreateGroup(userIDs []int64, name string) (map[string]any, error)

	// 消息/媒体
	ChatHistory(chatID int64, limit int, offset int64) (map[string]any, error)
	Media(messageID int32) (map[string]any, error)

	// 映射反查（把数字 ID 还原成 wxid，用于排障与对接）
	ResolveID(id int64) (map[string]any, error)
}

// extAction 是扩展动作的登记项。
type extAction struct {
	// name 是完整的动作名（含 wechat_ 前缀）
	name string
	// doc 是一句话说明，同时进 get_extended_actions 的返回
	doc string
	// params 是参数名列表（仅用于自描述）
	params []string
	// fn 是实际实现
	fn Extension
}

// extRegistry 构造扩展动作表。eb 为 nil 时所有动作返回 1404。
func extRegistry(eb ExtensionBackend) map[string]extAction {
	var reg = map[string]extAction{}
	if eb == nil {
		return reg
	}

	reg["wechat_get_client_status"] = extAction{
		name: "wechat_get_client_status", doc: "获取微信客户端运行状态（进程/PID/内存/登录态）",
		fn: func(p map[string]any) (any, error) { return eb.ClientStatus() },
	}
	reg["wechat_get_contact_profile"] = extAction{
		name: "wechat_get_contact_profile", doc: "获取联系人完整资料（备注/昵称/别名/头像）",
		params: []string{"user_id"},
		fn: func(p map[string]any) (any, error) {
			id, err := i64(p, "user_id")
			if err != nil {
				return nil, err
			}
			return eb.ContactProfile(id)
		},
	}
	reg["wechat_get_group_announcement"] = extAction{
		name: "wechat_get_group_announcement", doc: "获取群公告",
		params: []string{"group_id"},
		fn: func(p map[string]any) (any, error) {
			id, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			return eb.GroupAnnouncement(id)
		},
	}
	reg["wechat_set_group_announcement"] = extAction{
		name: "wechat_set_group_announcement", doc: "设置群公告（需群主/管理员）",
		params: []string{"group_id", "content"},
		fn: func(p map[string]any) (any, error) {
			id, err := i64(p, "group_id")
			if err != nil {
				return nil, err
			}
			content, _ := p["content"].(string)
			if content == "" {
				return nil, errors.New("content 不能为空")
			}
			if err := eb.SetGroupAnnouncement(id, content); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		},
	}
	reg["wechat_create_group"] = extAction{
		name: "wechat_create_group", doc: "创建群聊",
		params: []string{"user_ids", "name"},
		fn: func(p map[string]any) (any, error) {
			ids, err := i64Slice(p, "user_ids")
			if err != nil {
				return nil, err
			}
			if len(ids) < 2 {
				return nil, errors.New("至少需要 2 个成员")
			}
			name, _ := p["name"].(string)
			return eb.CreateGroup(ids, name)
		},
	}
	reg["wechat_get_chat_history"] = extAction{
		name: "wechat_get_chat_history", doc: "按会话拉取历史消息（支持分页）",
		params: []string{"chat_id", "limit", "offset"},
		fn: func(p map[string]any) (any, error) {
			id, err := i64(p, "chat_id")
			if err != nil {
				return nil, err
			}
			limit := 20
			if v, err := i64(p, "limit"); err == nil && v > 0 && v <= 200 {
				limit = int(v)
			}
			offset, _ := i64(p, "offset")
			return eb.ChatHistory(id, limit, offset)
		},
	}
	reg["wechat_get_media"] = extAction{
		name: "wechat_get_media", doc: "按消息 ID 取图片/语音/视频/文件的本地路径",
		params: []string{"message_id"},
		fn: func(p map[string]any) (any, error) {
			id, err := i64(p, "message_id")
			if err != nil {
				return nil, err
			}
			return eb.Media(int32(id))
		},
	}
	reg["wechat_resolve_id"] = extAction{
		name: "wechat_resolve_id", doc: "把 OneBot 数字 ID 还原成原始 wxid / 群号",
		params: []string{"id"},
		fn: func(p map[string]any) (any, error) {
			id, err := i64(p, "id")
			if err != nil {
				return nil, err
			}
			return eb.ResolveID(id)
		},
	}
	return reg
}

// ListExtensions 返回所有扩展动作的自描述（供 get_extended_actions 使用）。
func ListExtensions(eb ExtensionBackend) []map[string]any {
	reg := extRegistry(eb)
	out := make([]map[string]any, 0, len(reg))
	for _, a := range reg {
		item := map[string]any{
			"action": a.name,
			"doc":    a.doc,
			"kind":   "wechat-extension",
		}
		if len(a.params) > 0 {
			item["params"] = a.params
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["action"].(string) < out[j]["action"].(string)
	})
	return out
}

// wrapExt 给扩展动作的返回值套上统一外壳。
func wrapExt(action string, data any) map[string]any {
	return map[string]any{
		"wechat": true,
		"action": action,
		"data":   data,
	}
}

// i64Slice 解析 []int64 参数（JSON 解出来是 []any + float64）。
func i64Slice(p map[string]any, k string) ([]int64, error) {
	v, ok := p[k]
	if !ok {
		return nil, errors.New("missing " + k)
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, errors.New(k + " 必须是数组")
	}
	out := make([]int64, 0, len(raw))
	for _, e := range raw {
		switch x := e.(type) {
		case float64:
			out = append(out, int64(x))
		case int64:
			out = append(out, x)
		case string:
			n, err := strconv.ParseInt(x, 10, 64)
			if err != nil {
				return nil, errors.New(k + " 含非法整数")
			}
			out = append(out, n)
		default:
			return nil, errors.New(k + " 含非法类型")
		}
	}
	return out, nil
}
