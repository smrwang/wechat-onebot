package wechat

import "testing"

// TestChatHistoryNegativeOffset 负 offset 不能 panic。
//
// 回归背景：原来只挡了上界没挡下界，offset=-1 → hit[-1:] → panic。
// 调用链 actions → i64("offset") → ParseInt 允许负号，所以这是
// 远程可触发的进程崩溃，不是理论风险。
func TestChatHistoryNegativeOffset(t *testing.T) {
	src := &MemSource{cursor: Cursor{Shard: "mem", WalSalt: 1}, members: map[string][]Contact{}}
	src.Append(Message{Talker: "wxid_x", Type: MsgText, Content: "hi", CreateTime: 100, LocalID: 1})
	b := NewBackend(src, nil)
	if _, err := b.ChatHistory(100, 10, -1); err != nil {
		t.Logf("负 offset 返回错误（可接受）: %v", err)
	}
	// 只要不 panic 就算通过
}
