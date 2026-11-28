package onebot

// RFC6455 最小 WebSocket **客户端**实现（反向 WS 需要"连出去"，因此只需客户端侧）
// 零外部依赖：握手 + 帧编解码 + ping/pong + 关闭。
// 服务端帧解析（读）需支持掩码? RFC: 客户端发出的帧必须掩码，服务端发出的帧不掩码。
// 我们作为客户端：写帧要掩码；读帧不掩码。

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func tlsDial(d net.Dialer, network, addr, serverName string) (net.Conn, error) {
	return tls.DialWithDialer(&d, network, addr, &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	})
}

// WSConn 是一个已握手的 WebSocket 连接。
type WSConn struct {
	c   net.Conn
	br  *bufio.Reader
	bw  *bufio.Writer
	buf []byte

	// wmu 串行化写：心跳 goroutine 与请求响应 goroutine 会并发写同一连接，
	// 不加锁会让 bufio.Writer 的内部状态被并发修改（race detector 实测抓到）。
	wmu sync.Mutex
	// closed 标记已关闭，避免并发写已关闭的连接
	closed bool
}

// DialWS 建立 WebSocket 客户端连接。token 非空时通过 Authorization 头发送。
func DialWS(rawurl, token string, timeout time.Duration) (*WSConn, error) {
	return dialWSWithHeadersTimeout(rawurl, token, nil, timeout)
}

// dialWSWithHeaders 支持附加自定义头（X-Self-ID / X-Client-Role）。
func dialWSWithHeaders(rawurl, token string, headers map[string]string) (*WSConn, error) {
	return dialWSWithHeadersTimeout(rawurl, token, headers, 10*time.Second)
}

func dialWSWithHeadersTimeout(rawurl, token string, headers map[string]string, timeout time.Duration) (*WSConn, error) {
	u, err := url.Parse(rawurl)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	var c net.Conn
	d := net.Dialer{Timeout: timeout}
	if u.Scheme == "wss" {
		c, err = tlsDial(d, "tcp", host, u.Hostname())
	} else {
		c, err = d.Dial("tcp", host)
	}
	if err != nil {
		return nil, err
	}

	keyRaw := make([]byte, 16)
	if _, err := rand.Read(keyRaw); err != nil {
		c.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyRaw)

	var req strings.Builder
	req.WriteString("GET " + u.RequestURI() + " HTTP/1.1\r\n")
	req.WriteString("Host: " + u.Host + "\r\n")
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	req.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
	req.WriteString("Sec-WebSocket-Version: 13\r\n")
	if token != "" {
		req.WriteString("Authorization: Bearer " + token + "\r\n")
	}
	for k, v := range headers {
		req.WriteString(k + ": " + v + "\r\n")
	}
	req.WriteString("\r\n")
	if _, err := c.Write([]byte(req.String())); err != nil {
		c.Close()
		return nil, err
	}

	br := bufio.NewReader(c)
	status, err := br.ReadString('\n')
	if err != nil {
		c.Close()
		return nil, err
	}
	if !strings.Contains(status, "101") {
		c.Close()
		return nil, fmt.Errorf("ws: handshake status %q", strings.TrimSpace(status))
	}
	var accept string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			c.Close()
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Sec-WebSocket-Accept") {
			accept = strings.TrimSpace(v)
		}
	}
	if accept != wsAccept(key) {
		c.Close()
		return nil, errors.New("ws: bad Sec-WebSocket-Accept")
	}
	return &WSConn{c: c, br: br, bw: bufio.NewWriter(c)}, nil
}

func wsAccept(key string) string {
	h := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

// WriteText 发送一个文本帧（客户端帧必须掩码）。
func (w *WSConn) WriteText(payload []byte) error {
	return w.writeFrame(0x1, payload)
}

func (w *WSConn) WritePing(payload []byte) error { return w.writeFrame(0x9, payload) }
func (w *WSConn) WritePong(payload []byte) error { return w.writeFrame(0xA, payload) }

// Close 发送关闭帧并关闭底层连接。
func (w *WSConn) Close() error {
	w.wmu.Lock()
	if w.closed {
		w.wmu.Unlock()
		return nil
	}
	w.closed = true
	w.wmu.Unlock()
	// 关闭帧尽力而为（不阻塞关闭流程）
	_ = w.writeFrame(0x8, nil)
	return w.c.Close()
}

func (w *WSConn) writeFrame(opcode byte, payload []byte) error {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	if w.closed {
		return io.ErrClosedPipe
	}
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|opcode) // FIN + opcode
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n)|0x80) // MASK
	case n <= 0xFFFF:
		hdr = append(hdr, 126|0x80, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 127|0x80)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, b[:]...)
	}
	mask := make([]byte, 4)
	if _, err := rand.Read(mask); err != nil {
		return err
	}
	hdr = append(hdr, mask...)
	buf := make([]byte, n)
	for i := 0; i < n; i++ {
		buf[i] = payload[i] ^ mask[i%4]
	}
	if _, err := w.bw.Write(hdr); err != nil {
		return err
	}
	if _, err := w.bw.Write(buf); err != nil {
		return err
	}
	return w.bw.Flush()
}

// ReadMessage 读取一条完整消息（自动处理分片与 ping/pong）。返回 opcode 与负载。
func (w *WSConn) ReadMessage() (byte, []byte, error) {
	var opcode byte
	var out []byte
	for {
		fin, op, payload, err := w.readFrame()
		if err != nil {
			return 0, nil, err
		}
		switch op {
		case 0x9: // ping
			_ = w.WritePong(payload)
			continue
		case 0xA: // pong
			continue
		case 0x8: // close
			return 0x8, payload, io.EOF
		}
		if opcode == 0 {
			opcode = op
		}
		out = append(out, payload...)
		if fin {
			return opcode, out, nil
		}
	}
}

// maxFramePayload 是单帧载荷上限（1 MiB）。
//
// OneBot 的 API 请求/响应和事件都不会到这个量级（最大的是带 base64 的
// 多媒体字段，通常 < 100 KiB）。设上限是为了让畸形帧快速失败，
// 而不是先分配几百 MB 再 OOM。
const maxFramePayload = 1 << 20

func (w *WSConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(w.br, h[:]); err != nil {
		return
	}
	fin = h[0]&0x80 != 0
	opcode = h[0] & 0x0F
	masked := h[1]&0x80 != 0
	n := int(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(w.br, b[:]); err != nil {
			return
		}
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(w.br, b[:]); err != nil {
			return
		}
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	// 帧长度必须校验上限。
	//
	// 踩过：n 来自对端的 8 字节长度字段，`int(binary.BigEndian.Uint64(b[:]))`
	// 在 64 位机上会把 >=2^63 的值变成负数，随后 make([]byte, 负数)
	// 直接 panic。这条路径不在任何 recover 保护内 → **整个进程退出**。
	// 一个恶意/损坏的帧就能打死适配器。
	if n < 0 || n > maxFramePayload {
		err = fmt.Errorf("websocket: 帧载荷超限（声明 %d 字节，上限 %d）", n, maxFramePayload)
		return
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(w.br, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(w.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return
}
