package wechat

// MMojoSender：通过 MMojo IPC 向微信主进程投递「发送消息」指令。
//
// 现状（**必须如实告知调用方**）：
//   - 微信 4.x 的消息发送走 libmmmojo.so 的 SendMMMojoWriteInfo，
//     主进程与 WeChatAppEx 通过该通道通信；
//   - 该通道的请求体是内部 protobuf，字段编号**未经本机实测解码**；
//   - 因此本实现**尚未打通真实发送**，所有发送方法都会返回 ErrNoAbility，
//     OneBot 层会如实返回 retcode 1404，绝不会假装成功。
//
// 为什么保留这个文件而不是删掉：
//   1. 发送能力在协议层必须有一等公民位置（Sender 接口），删掉会让 onebot
//      层误以为"微信支持发送"；
//   2. 这里是唯一合法的接线点：一旦 MMojo 协议解码完成，只需实现
//      writeMojoPacket() 即可通电，其余代码不用动。
//
// 绝对禁止的替代做法（已在 docs/01 记录）：
//   - XSendEvent / XTEST / uinput 模拟键盘输入
//   - 截图 + OCR 定位输入框
//   - 任何"看起来发了"的假成功

import (
	"fmt"
	"sync"
)

// mojoTransport 是 MMojo 通道的抽象。真实实现需要：
//  1. 找到微信主进程持有的 MMojo 客户端句柄 / socket
//  2. 构造 protobuf 请求（包含 talker、消息类型、内容、client_msg_id）
//  3. 调用 SendMMMojoWriteInfo 并等待回执
//
// 目前 transport 为 nil，代表"通道未接通"。
type mojoTransport interface {
	IsConnected() bool
	SendText(talker string, text string) (int64, error)
	SendImage(talker string, path string) (int64, error)
	Recall(svrID int64) error
}

// MMojoSender 实现 Sender，但在 transport 未接通时如实拒绝。
type MMojoSender struct {
	mu        sync.RWMutex
	transport mojoTransport
	pending   map[string]int64 // clientMsgID -> 发送时刻（去重用）
}

func NewMMojoSender() *MMojoSender {
	return &MMojoSender{pending: map[string]int64{}}
}

// Attach 注入已接通的通道（协议解码完成后调用）。
func (s *MMojoSender) Attach(t mojoTransport) {
	s.mu.Lock()
	s.transport = t
	s.mu.Unlock()
}

// Connected 报告发送通道是否真的接通。
func (s *MMojoSender) Connected() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.transport != nil && s.transport.IsConnected()
}

// Status 给健康检查用。
func (s *MMojoSender) Status() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	connected := s.transport != nil && s.transport.IsConnected()
	reason := "MMojo 通道未接通：微信 4.x 发送协议未解码"
	if connected {
		reason = ""
	}
	return map[string]interface{}{
		"connected": connected,
		"pending":   len(s.pending),
		"reason":    reason,
	}
}

func (s *MMojoSender) SendText(talker string, segs []Segment) (int64, error) {
	if talker == "" {
		return 0, fmt.Errorf("%w: 空 talker", ErrSchema)
	}
	if len(segs) == 0 {
		return 0, fmt.Errorf("%w: 空消息", ErrSchema)
	}
	for _, seg := range segs {
		if seg.Kind != "text" {
			return 0, fmt.Errorf("%w: MMojo 通道仅支持文本段，收到 %s", ErrSchema, seg.Kind)
		}
	}
	s.mu.RLock()
	t := s.transport
	ok := t != nil && t.IsConnected()
	s.mu.RUnlock()
	if !ok {
		return 0, ErrNoAbility
	}
	var buf []byte
	for _, seg := range segs {
		buf = append(buf, seg.Text...)
	}
	return t.SendText(talker, string(buf))
}

func (s *MMojoSender) Recall(svrID int64) error {
	s.mu.RLock()
	t := s.transport
	ok := t != nil && t.IsConnected()
	s.mu.RUnlock()
	if !ok {
		return ErrNoAbility
	}
	return t.Recall(svrID)
}

// CanSendImage / CanSendRecord 报告"能否发送图片/语音"。
// 图片发送依赖 MMojo 的文件上传子协议，与文本不同，未解码前一律 false。
func (s *MMojoSender) CanSendImage() bool { return false }

// CanSendRecord 同理：语音发送需要独立子协议，未解码前一律 false。
func (s *MMojoSender) CanSendRecord() bool { return false }

var _ Sender = (*MMojoSender)(nil)
