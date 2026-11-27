package onebot

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// tcpPair 返回 (client, server) 两个真实 TCP 连接：
// 用 net.Pipe 做帧测试会因为它是同步无缓冲管道而死锁，TCP 有内核缓冲更接近真实行为。
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		ch <- res{c, err}
	}()
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	return cli, r.c
}

// 校验客户端帧：必须掩码、长度编码正确、负载可还原
func TestWSFrameRoundTrip(t *testing.T) {
	cli, srv := tcpPair(t)
	defer cli.Close()
	defer srv.Close()
	w := &WSConn{c: cli, br: bufio.NewReader(cli), bw: bufio.NewWriter(cli)}

	payloads := [][]byte{
		[]byte("small"),
		[]byte("x125-"),
		make([]byte, 126),
		make([]byte, 70000),
	}
	go func() {
		for _, p := range payloads {
			if err := w.WriteText(p); err != nil {
				return
			}
		}
	}()

	br := bufio.NewReader(srv)
	for i, want := range payloads {
		var h [2]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			t.Fatalf("#%d header: %v", i, err)
		}
		if h[0]&0x0F != 0x1 {
			t.Fatalf("#%d opcode = %x, want 1", i, h[0]&0x0F)
		}
		if h[1]&0x80 == 0 {
			t.Fatalf("#%d 客户端帧必须带掩码", i)
		}
		n := int(h[1] & 0x7F)
		switch n {
		case 126:
			var b [2]byte
			_, _ = io.ReadFull(br, b[:])
			n = int(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			_, _ = io.ReadFull(br, b[:])
			n = int(binary.BigEndian.Uint64(b[:]))
		}
		if n != len(want) {
			t.Fatalf("#%d len = %d, want %d", i, n, len(want))
		}
		var mask [4]byte
		_, _ = io.ReadFull(br, mask[:])
		got := make([]byte, n)
		_, _ = io.ReadFull(br, got)
		for k := range got {
			got[k] ^= mask[k%4]
		}
		if string(got) != string(want) {
			t.Fatalf("#%d payload 不一致 (len %d)", i, n)
		}
	}
}

// 服务端帧不掩码；客户端应收到 "hi"，且对 ping 自动回 pong
func TestWSReadServerFrame(t *testing.T) {
	cli, srv := tcpPair(t)
	defer cli.Close()
	defer srv.Close()
	w := &WSConn{c: cli, br: bufio.NewReader(cli), bw: bufio.NewWriter(cli)}

	if _, err := srv.Write([]byte{0x89, 0x04, 'p', 'i', 'n', 'g'}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Write([]byte{0x81, 0x02, 'h', 'i'}); err != nil {
		t.Fatal(err)
	}

	op, data, err := w.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if op != 0x1 || string(data) != "hi" {
		t.Fatalf("op=%x data=%q", op, data)
	}

	// 校验自动回 pong
	srv.SetReadDeadline(time.Now().Add(2 * time.Second))
	var h [2]byte
	if _, err := io.ReadFull(srv, h[:]); err != nil {
		t.Fatalf("未收到 pong: %v", err)
	}
	if h[0]&0x0F != 0xA {
		t.Fatalf("期望 pong，收到 opcode=%x", h[0]&0x0F)
	}
}
