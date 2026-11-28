package onebot

import (
	"testing"
)

// 覆盖矩阵：记录每个 action 的实测行为（不冒充标准）。
// 这是"能力覆盖率"的可执行清单，改代码时必须同步。
func TestActionCoverageMatrix(t *testing.T) {
	s, _ := newTestServer(t)
	type row struct {
		action string
		want   int
		note   string
	}
	rows := []row{
		// 已实现（fake backend 下均成功）
		{"send_msg", RetBadParam, "缺 message_type 时按 private 处理→缺 user_id →100"},
		{"send_private_msg", RetOK, ""},
		{"send_group_msg", RetOK, ""},
		{"delete_msg", RetOK, ""},
		{"get_msg", RetOK, ""},
		{"get_group_msg_history", RetOK, "内存已加载范围内可用"},
		{"get_friend_msg_history", RetOK, "内存已加载范围内可用"},
		{"get_login_info", RetOK, ""},
		{"get_friend_list", RetOK, ""},
		{"get_group_list", RetOK, ""},
		{"get_group_member_list", RetOK, ""},
		{"get_group_info", RetOK, ""},
		{"get_group_member_info", RetOK, ""},
		{"get_credentials", RetOK, "微信无 cookie 体系，返回自有字段"},
		{"can_send_image", RetOK, ""},
		{"can_send_record", RetOK, ""},
		{"get_status", RetOK, ""},
		{"get_version_info", RetOK, ""},
		{"clean_cache", RetOK, ""},
		{"set_group_card", RetOK, ""},
		{"set_group_leave", RetOK, ""},
		{"set_friend_add_request", RetOK, ""},
		{"set_group_add_request", RetOK, ""},
		{"set_restart", RetAsync, "规范要求 status=async"},
		{"restart", RetAsync, "别名"},
		// 微信无能力
		{"send_like", RetNoAbility, ""},
		{"set_group_ban", RetNoAbility, ""},
		{"set_group_special_title", RetNoAbility, ""},
		{"get_cookies", RetNoAbility, ""},
		{"get_csrf_token", RetNoAbility, ""},
		{"get_stranger_info", RetNoAbility, "微信不向非好友返回资料"},
		{"get_forward_msg", RetNoAbility, "未接入解析"},
		{"get_image", RetNoAbility, "未接入媒体层"},
		{"get_record", RetNoAbility, "未接入媒体层"},
		{"set_group_kick", RetNoAbility, "fake 下返回无能力；真实实现待 S3"},
		{"set_group_admin", RetNoAbility, "同上"},
		// 未知
		{"definitely_unknown", RetUnsupported, ""},
	}
	for _, r := range rows {
		body := "{}"
		if r.action == "send_private_msg" {
			body = `{"user_id":1,"message":"x"}`
		}
		if r.action == "send_group_msg" {
			body = `{"group_id":1,"message":"x"}`
		}
		if r.action == "delete_msg" || r.action == "get_msg" {
			body = `{"message_id":1}`
		}
		if r.action == "get_group_member_list" || r.action == "get_group_info" {
			body = `{"group_id":1}`
		}
		if r.action == "get_group_member_info" {
			body = `{"group_id":1,"user_id":2}`
		}
		if r.action == "get_group_msg_history" {
			body = `{"group_id":1,"count":10}`
		}
		if r.action == "get_friend_msg_history" {
			body = `{"user_id":2,"count":10}`
		}
		if r.action == "get_stranger_info" {
			body = `{"user_id":2}`
		}
		if r.action == "set_group_card" {
			body = `{"group_id":1,"user_id":2,"card":"c"}`
		}
		if r.action == "set_group_leave" {
			body = `{"group_id":1}`
		}
		if r.action == "set_friend_add_request" {
			body = `{"flag":"f","approve":true}`
		}
		if r.action == "set_group_add_request" {
			body = `{"flag":"f","sub_type":"invite","approve":true}`
		}
		if r.action == "set_group_kick" || r.action == "set_group_admin" {
			body = `{"group_id":1,"user_id":2}`
		}
		_, resp := call(t, s, "POST", "/"+r.action+"?access_token=secret", body, "application/json", "")
		if resp.RetCode != r.want {
			t.Fatalf("%s: retcode=%d want %d (%s) %s", r.action, resp.RetCode, r.want, resp.Message, r.note)
		}
	}
	t.Logf("覆盖矩阵 %d 个 action 全部符合预期", len(rows))
}
