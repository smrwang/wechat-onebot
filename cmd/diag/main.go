package main

import (
	"fmt"
	"os"
	"wechat-onebot/internal/wechat"
)

func main() {
	pid := 0
	if len(os.Args) > 1 {
		fmt.Sscan(os.Args[1], &pid)
	}
	src := wechat.NewMemPageSource(pid)
	if err := src.Scan(); err != nil {
		fmt.Println("scan:", err)
		return
	}
	d := src.DebugAttribution()
	fmt.Println("sessions:", d["sessions"])
	fmt.Println("消息表:")
	for _, t := range d["tables"].([]string) {
		fmt.Println("  ", t)
	}
	for _, r := range d["messages"].([]wechat.MessageInfo) {
		fmt.Printf("  talker=%-24q unattr=%-5v text=%q\n", r.Talker, r.Unattr, r.Text)
	}
}
