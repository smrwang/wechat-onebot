package onebot

// 反向 WebSocket 客户端：
//   - 连出时携带 X-Self-ID / X-Client-Role / Authorization: Bearer
//   - 支持 api / event / universal 三种角色
//   - universal/api 角色可接收 action 请求并按 echo 回包
//   - 断线指数退避重连（1,2,4,8,16,30s 上限，带抖动）
//   - 心跳按 meta_event.heartbeat 周期推送

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"net"
	"net/http"
	"sync"
	"time"
)

// pingInterval 是反向 WS 的心跳/ping 周期。
//
// 它同时决定读超时（3 倍）。取 30s 的理由：
//   - 太长：对端静默断网后要等很久才发现
//   - 太短：正常网络抖动就会误判掉线
//
// 30s × 3 = 90s 内必然发现僵死连接，比 TCP 自身重传超时（约 15 分钟）快得多。
const pingInterval = 30 * time.Second

type wsClient struct {
	srv  *Server
	url  string
	role string

	mu   sync.Mutex
	conn *WSConn

	// out 是事件发送队列。
	//
	// 为什么需要：原来 PushEvent 是**同步串行**写每个客户端，
	// 任何一个慢客户端（对端不读 socket、网络拥塞）都会把整条事件泵
	// 拖死 —— 表现是"所有下游一起收不到事件"。
	// 改成每条连接独立队列：慢的只丢自己的，不影响别人。
	out chan []byte
	// dropped 记录因队列满而丢弃的事件数（诊断用）。
	dropped int64
	// closed 标记连接是否已关，防止向已关闭队列写入 panic。
	closed bool
}

// Start 启动所有反向 WS 连接与心跳（阻塞直到 ctx 结束）。
// startPump 让支持主动泵事件的 Backend 把事件推进 Server。
// 协议层只依赖 Pumpable 契约，不关心底层是内存扫描还是别的实现。
func (s *Server) startPump(ctx context.Context) {
	p, ok := s.backend.(Pumpable)
	if !ok {
		return
	}
	p.SetEmitter(func(ev any) { s.PushEvent(ev) })
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// 单次失败不致命：数据源可能正在重扫或微信重启。
				_ = p.Pump(ctx)
			}
		}
	}()
}

func (s *Server) Start(ctx context.Context) {
	s.startPump(ctx)
	if s.cfg.HTTPAddr != "" {
		mux := http.NewServeMux()
		mux.Handle("/", s)
		srv := &http.Server{Addr: s.cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutCtx)
		}()
		go func() {
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("[onebot] http api 退出: %v", err)
			}
		}()
		log.Printf("[onebot] HTTP API 监听 %s", s.cfg.HTTPAddr)
	}

	for _, u := range s.cfg.WSURLs {
		c := &wsClient{srv: s, url: u, role: s.cfg.WSRole, out: make(chan []byte, eventQueueSize)}
		// 独立写协程：事件投递与连接读循环解耦，
		// 慢下游只堵自己的队列，不影响其他下游和 Pump。
		go c.writeLoop(ctx)
		go c.run(ctx)
	}
	if len(s.cfg.WSURLs) > 0 {
		go s.heartbeatLoop(ctx)
	}
	<-ctx.Done()
	s.closing.Store(true)
	s.mu.Lock()
	for _, e := range s.events {
		e.close()
	}
	s.mu.Unlock()
}

func (c *wsClient) run(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := c.connectAndServe(ctx)
		if ctx.Err() != nil {
			return
		}
		log.Printf("[onebot] ws %s 断开: %v；%s 后重连", c.url, err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter(backoff)):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func jitter(d time.Duration) time.Duration {
	return d/2 + time.Duration(rand.Int63n(int64(d/2)+1))
}

func (c *wsClient) connectAndServe(ctx context.Context) error {
	conn, err := dialWSWithHeaders(c.url, c.srv.cfg.AccessToken, map[string]string{
		"X-Self-ID":     itoa(c.srv.cfg.SelfID),
		"X-Client-Role": c.role,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	if c.role != "api" {
		c.srv.addEventClient(c)
	}
	defer func() {
		if c.role != "api" {
			c.srv.removeEventClient(c)
		}
		c.mu.Lock()
		c.conn = nil
		c.mu.Unlock()
		_ = conn.Close()
	}()

	if c.role == "api" || c.role == "universal" {
		return c.readLoop(ctx, conn)
	}
	// 纯 event 角色：只发不收，等待 ctx 结束或连接关闭
	<-ctx.Done()
	return ctx.Err()
}

func (c *wsClient) readLoop(ctx context.Context, conn *WSConn) error {
	for {
		// 每次读之前设读超时。
		//
		// 踩过：这里原来没有任何 deadline，`grep SetReadDeadline` 在
		// 反向 WS 路径上完全为空。对端静默断网（网线拔了、中间设备丢
		// 状态）时 TCP 不会立刻报错，ReadMessage 就永久阻塞 ——
		// 重连逻辑永远走不到，连接"看起来还活着"但一条事件都发不出去。
		//
		// 超时取 pingInterval 的 3 倍：正常心跳会不断把 deadline 往后推，
		// 连续三个周期没有任何数据就判定连接已死，交给上层重连。
		_ = conn.c.SetReadDeadline(time.Now().Add(3 * pingInterval))
		op, data, err := conn.ReadMessage()
		if err != nil {
			// 超时也是"连接已死"，用可辨识的错误让上层走重连
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return fmt.Errorf("websocket: 读超时（%.0fs 无数据，连接判定为僵死）",
					3*pingInterval.Seconds())
			}
			return err
		}
		if op == 0x8 {
			return errClosed
		}
		var req struct {
			Action string         `json:"action"`
			Params map[string]any `json:"params"`
			Echo   any            `json:"echo"`
		}
		if err := json.Unmarshal(data, &req); err != nil {
			continue // 非法帧忽略（不崩）
		}
		// echo 回填统一走 APIResponse.WithEcho 一条路径，与 HTTP 侧同源。
		// 之前这里是"匿名结构体 + 内嵌 APIResponse + 自带 Echo 字段"自己拼的，
		// 结果是两套序列化规则并存（HTTP 修了 omitempty 的洞，WS 仍然有），
		// 且内嵌结构体与 MarshalJSON 组合时会丢掉 echo。统一后只在一处控制。
		//
		// 优先取解析后的顶层 req.Echo；顶层没有时再回原始帧找（见 reqRawEcho）。
		echo, hasEcho := req.Echo, req.Echo != nil
		if !hasEcho {
			echo, hasEcho = reqRawEcho(data)
		}
		resp := c.srv.Dispatch(req.Action, req.Params).WithEcho(echo, hasEcho)
		out, err := json.Marshal(resp)
		if err != nil {
			continue
		}
		if err := conn.WriteText(out); err != nil {
			return err
		}
	}
}

// reqRawEcho 从原始帧里取顶层 echo。
//
// 为什么还要单独取一次：规范把 echo 放在请求体顶层（{"action":..,"params":..,"echo":..}），
// 但生态里有实现把 echo 塞进 params 里。两条路径都认，优先级按规范走顶层优先。
func reqRawEcho(raw []byte) (any, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, false
	}
	v, ok := top["echo"]
	if !ok {
		return nil, false
	}
	var out any
	if err := json.Unmarshal(v, &out); err != nil {
		// echo 是任意 JSON；解不出来就按原始字节当字符串回传，绝不丢
		return string(v), true
	}
	if out == nil {
		// 显式 null：视为"带了 echo"，回 null
		return nil, true
	}
	return out, true
}

func (c *wsClient) send(payload []byte) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errNotConnected
	}
	return conn.WriteText(payload)
}

func (c *wsClient) close() {
	c.mu.Lock()
	c.closed = true
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	c.mu.Unlock()
}

// PushEvent 向所有 event/universal 连接广播一个事件。
func (s *Server) PushEvent(ev any) {
	payload, err := json.Marshal(ev)
	if err != nil {
		return
	}
	s.mu.RLock()
	clients := append([]*wsClient(nil), s.events...)
	s.mu.RUnlock()
	// 非阻塞投递：队列满就丢弃并计数，绝不让一个慢客户端拖死事件泵。
	for _, c := range clients {
		c.enqueue(payload)
	}
}

// eventQueueSize 是每个下游连接的事件缓冲深度。
// 512 条足够吸收正常的网络抖动与短暂处理停顿；
// 再大就是在掩盖问题（下游真的跟不上了，丢比积压好）。
const eventQueueSize = 512

// enqueue 非阻塞投递一条事件。
func (c *wsClient) enqueue(payload []byte) {
	c.mu.Lock()
	if c.closed || c.out == nil {
		c.mu.Unlock()
		return
	}
	ch := c.out
	c.mu.Unlock()

	select {
	case ch <- payload:
	default:
		// 队列满：丢这条，计数。下游读得慢是它的问题，不是全体的。
		c.mu.Lock()
		c.dropped++
		n := c.dropped
		c.mu.Unlock()
		if n%100 == 1 { // 每丢 100 条提示一次，避免刷屏
			log.Printf("[onebot] 下游 %s 事件积压，已丢弃 %d 条", c.role, n)
		}
	}
}

// writeLoop 串行消费本连接的事件队列。
func (c *wsClient) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case payload, ok := <-c.out:
			if !ok {
				return
			}
			if err := c.send(payload); err != nil {
				log.Printf("[onebot] 事件推送失败(%s): %v", c.role, err)
			}
		}
	}
}

func (s *Server) addEventClient(c *wsClient) {
	s.mu.Lock()
	s.events = append(s.events, c)
	s.mu.Unlock()
}

func (s *Server) removeEventClient(c *wsClient) {
	s.mu.Lock()
	for i, x := range s.events {
		if x == c {
			s.events = append(s.events[:i], s.events[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
}

func (s *Server) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(time.Duration(s.cfg.HeartbeatMS) * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			st := s.Status()
			s.PushEvent(MetaEvent{
				EventBase:     EventBase{Time: time.Now().Unix(), SelfID: s.cfg.SelfID, PostType: "meta_event"},
				MetaEventType: "heartbeat",
				Interval:      s.cfg.HeartbeatMS,
				Status:        &st,
			})
		}
	}
}

var (
	errClosed       = &wsErr{"websocket closed by peer"}
	errNotConnected = &wsErr{"websocket not connected"}
)

type wsErr struct{ msg string }

func (e *wsErr) Error() string { return e.msg }

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
