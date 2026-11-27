// probe：验证 MemPageSource 能读出真实微信数据。
package main

import (
	"fmt"
	"os"
	"strconv"

	"wechat-onebot/internal/wechat"
)

func main() {
	pid := 0
	if len(os.Args) > 1 {
		pid, _ = strconv.Atoi(os.Args[1])
	}
	if pid == 0 {
		pid = wechat.FindWeChatPID()
	}
	if pid == 0 {
		fmt.Fprintln(os.Stderr, "未找到微信进程")
		os.Exit(1)
	}
	src := wechat.NewMemPageSource(pid)
	if err := src.Scan(); err != nil {
		fmt.Fprintf(os.Stderr, "[!] scan: %v\n", err)
	}
	fmt.Printf("[i] pid=%d stats=%v\n", pid, src.Stats())
	if li, err := src.Login(); err == nil {
		fmt.Printf("[i] login: %+v\n", li)
	} else {
		fmt.Printf("[!] login: %v\n", err)
	}
	if gs, err := src.Groups(); err == nil {
		fmt.Printf("[i] 群 %d 个\n", len(gs))
	}
	if fs, err := src.Friends(); err == nil {
		fmt.Printf("[i] 好友 %d 个\n", len(fs))
	}
	msgs, cur, err := src.ReadNew(wechat.Cursor{}, 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[!] readnew: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[i] 消息 %d 条, cursor=%+v\n", len(msgs), cur)
	for i, m := range msgs {
		if i >= 40 {
			break
		}
		fmt.Printf("  %d type=%d sid=%d talker=%s %q\n", m.CreateTime, m.Type, m.SvrID, m.Talker, trunc(m.Content, 50))
	}
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
