package wechat

import (
	"encoding/binary"
	"testing"
)

// ---- 合成 SQLite 页构造（用于单元测试，不依赖真实微信进程） ----

// putVarint 写 SQLite 大端 7-bit varint。
func putVarint(dst []byte, v uint64) int {
	if v <= 0x7F {
		dst[0] = byte(v)
		return 1
	}
	var tmp [9]byte
	n := 0
	for {
		tmp[n] = byte(v & 0x7F)
		n++
		v >>= 7
		if v == 0 {
			break
		}
	}
	for i := 0; i < n; i++ {
		b := tmp[n-1-i]
		if i < n-1 {
			b |= 0x80
		}
		dst[i] = b
	}
	return n
}

// buildRecord 构造一个 SQLite record：给定字段类型与值。
type field struct {
	typ  uint64
	data []byte
}

func buildRecord(fields []field) []byte {
	// SQLite record header = [header_total_len varint][type varints...]
	// header_total_len 包含自己的字节数。
	var typeBytes []byte
	tmp := make([]byte, 9)
	for _, f := range fields {
		n := putVarint(tmp, f.typ)
		typeBytes = append(typeBytes, tmp[:n]...)
	}
	selfLen := 1
	for {
		total := len(typeBytes) + selfLen
		n := varintLen(uint64(total))
		if n == selfLen {
			break
		}
		selfLen = n
	}
	hdr := make([]byte, 0, selfLen+len(typeBytes))
	n := putVarint(tmp, uint64(selfLen+len(typeBytes)))
	hdr = append(hdr, tmp[:n]...)
	hdr = append(hdr, typeBytes...)

	var body []byte
	for _, f := range fields {
		body = append(body, f.data...)
	}
	return append(hdr, body...)
}

func varintLen(v uint64) int {
	if v <= 0x7F {
		return 1
	}
	n := 0
	for v > 0 {
		n++
		v >>= 7
	}
	return n
}

// buildLeafPage 构造一个自洽的表叶子页（0x0D）。
func buildLeafPage(rows [][]byte, rowids []int64) []byte {
	pg := make([]byte, sqlPageSize)
	pg[0] = 0x0D
	ncell := len(rows)
	binary.BigEndian.PutUint16(pg[3:5], uint16(ncell))

	// cell content 从页尾往前放
	contentEnd := sqlPageSize
	offsets := make([]int, ncell)
	for i := ncell - 1; i >= 0; i-- {
		payload := rows[i]
		var cell []byte
		tmp := make([]byte, 9)
		n := putVarint(tmp, uint64(len(payload)))
		cell = append(cell, tmp[:n]...)
		n = putVarint(tmp, uint64(rowids[i]))
		cell = append(cell, tmp[:n]...)
		cell = append(cell, payload...)
		contentEnd -= len(cell)
		copy(pg[contentEnd:], cell)
		offsets[i] = contentEnd
	}
	binary.BigEndian.PutUint16(pg[5:7], uint16(contentEnd))
	for i := 0; i < ncell; i++ {
		binary.BigEndian.PutUint16(pg[8+2*i:10+2*i], uint16(offsets[i]))
	}
	return pg
}

// ---- 测试 ----

func TestPlausibleBTreePage(t *testing.T) {
	rec := buildRecord([]field{{1, []byte{42}}})
	pg := buildLeafPage([][]byte{rec}, []int64{1})
	if !plausibleBTreePage(pg) {
		t.Fatal("合成叶子页应被判为合理")
	}

	// 全零页必须被拒
	if plausibleBTreePage(make([]byte, sqlPageSize)) {
		t.Fatal("全零页不应通过")
	}

	// 填充数据 0d 00 0d 00 ... 必须被拒
	filler := make([]byte, sqlPageSize)
	for i := 0; i < sqlPageSize; i += 2 {
		filler[i] = 0x0D
	}
	if plausibleBTreePage(filler) {
		t.Fatal("填充数据不应通过")
	}

	// cell 指针越界必须被拒
	bad := buildLeafPage([][]byte{rec}, []int64{1})
	binary.BigEndian.PutUint16(bad[8:10], 10) // < content_start
	if plausibleBTreePage(bad) {
		t.Fatal("cell 指针小于 content_start 应被拒")
	}
}

func TestSQLRecord(t *testing.T) {
	payload := buildRecord([]field{
		{1, []byte{7}},              // int 7
		{12 + 2*5, []byte("hello")}, // text len 5 (22 = 12+10)
		{0, nil},                    // NULL
	})
	vals := sqlRecord(payload)
	if vals == nil {
		t.Fatal("record 解析失败")
	}
	if len(vals) != 3 {
		t.Fatalf("字段数 = %d, want 3", len(vals))
	}
	if toI64(vals[0]) != 7 {
		t.Errorf("vals[0] = %v, want 7", vals[0])
	}
	if b, ok := vals[1].([]byte); !ok || string(b) != "hello" {
		t.Errorf("vals[1] = %v, want hello", vals[1])
	}
	if vals[2] != nil {
		t.Errorf("vals[2] = %v, want nil", vals[2])
	}
}

func TestAsWeChatMessage(t *testing.T) {
	// 构造一条 17 列消息 record
	ts := int64(1790766311)
	f := make([]field, 17)
	f[0] = field{0, nil}                       // local_id NULL
	f[1] = field{6, i64b(3240667799491243476)} // server_id
	f[2] = field{1, []byte{1}}                 // local_type = 1 (文本)
	f[3] = field{6, i64b(1790766311000)}       // sort_seq
	f[4] = field{1, []byte{9}}                 // real_sender_id
	f[5] = field{5, i64b(ts)[2:]}              // create_time (6 字节)
	f[6] = field{1, []byte{3}}
	f[7] = field{1, []byte{0}}
	f[8] = field{1, []byte{0}}
	f[9] = field{4, []byte{0x30, 0x92, 0x8c, 0x3a}}
	f[10] = field{1, []byte{2}}
	f[11] = field{12 + 2*19, []byte("wxid_sender_abc12:\n")} // 19 字节
	f[12] = field{12 + 2*12, []byte("你好世界")}                 // message_content (12 字节)
	f[13] = field{12, []byte("")}
	f[14] = field{12 + 2*3, []byte{0x44, 0x10, 0x01}}
	f[15] = field{1, []byte{0}}
	f[16] = field{1, []byte{4}}
	payload := buildRecord(f)

	vals := sqlRecord(payload)
	if vals == nil {
		t.Fatal("消息 record 解析失败")
	}
	if len(vals) != 17 {
		t.Fatalf("列数 = %d, want 17", len(vals))
	}

	msg, ok := asWeChatMessage(vals, 105)
	if !ok {
		t.Fatal("应识别为微信消息")
	}
	if msg.LocalID != 105 {
		t.Errorf("LocalID = %d, want 105", msg.LocalID)
	}
	if msg.SvrID != 3240667799491243476 {
		t.Errorf("SvrID = %d", msg.SvrID)
	}
	if msg.Type != MsgText {
		t.Errorf("Type = %d, want %d", msg.Type, MsgText)
	}
	if msg.CreateTime != ts {
		t.Errorf("CreateTime = %d, want %d", msg.CreateTime, ts)
	}
	if msg.Content != "你好世界" {
		t.Errorf("Content = %q", msg.Content)
	}
}

func i64b(v int64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(v))
	return b
}

func TestAsContactProfile(t *testing.T) {
	f := make([]field, 22)
	for i := range f {
		f[i] = field{0, nil}
	}
	f[1] = field{12 + 2*7, []byte("wxid_ab")}
	f[2] = field{1, []byte{1}}
	f[3] = field{12, []byte("")}
	f[11] = field{12 + 2*6, []byte("张三")}
	f[14] = field{12 + 2*9, []byte("https://x")}
	f[20] = field{12, []byte{0x10, 0x00}}
	f[21] = field{1, []byte{0}}
	vals := sqlRecord(buildRecord(f))
	if vals == nil {
		t.Fatal("profile record 解析失败")
	}
	c, ok := asContactProfile(vals)
	if !ok {
		t.Fatal("应识别为联系人")
	}
	if c.UserName != "wxid_ab" {
		t.Errorf("UserName = %q", c.UserName)
	}
	if c.NickName != "张三" {
		t.Errorf("NickName = %q", c.NickName)
	}
	if !c.IsFriend {
		t.Error("应标记为好友")
	}
	if c.DisplayName() != "张三" {
		t.Errorf("DisplayName = %q", c.DisplayName())
	}
}

func TestAsSessionGroup(t *testing.T) {
	f := make([]field, 19)
	for i := range f {
		f[i] = field{0, nil}
	}
	f[0] = field{12 + 2*12, []byte("123@chatroom")}
	f[7] = field{12 + 2*6, []byte("摘要")} // 6 字节
	f[10] = field{5, i64b(1790765249)[2:]}
	f[13] = field{1, []byte{5}}
	f[14] = field{1, []byte{1}}
	vals := sqlRecord(buildRecord(f))
	if vals == nil {
		t.Fatal("session record 解析失败")
	}
	s, ok := asSession(vals)
	if !ok {
		t.Fatal("应识别为会话")
	}
	if s.Talker != "123@chatroom" {
		t.Errorf("Talker = %q", s.Talker)
	}
	if s.Unread != 5 {
		t.Errorf("Unread = %d, want 5", s.Unread)
	}
	if s.UpdateTime != 1790765249 {
		t.Errorf("UpdateTime = %d", s.UpdateTime)
	}
	// 群会话应能被识别为 group
	if !IsGroupTalker(s.Talker) {
		t.Error("应识别为群")
	}
}

func TestMMojoSenderRefusesHonestly(t *testing.T) {
	s := NewMMojoSender()
	if s.Connected() {
		t.Fatal("未 Attach 时不应报告已连接")
	}
	if _, err := s.SendText("wxid_x", []Segment{{Kind: "text", Text: "hi"}}); err == nil {
		t.Fatal("未接通时必须返回错误，不能假成功")
	}
	if s.CanSendImage() || s.CanSendRecord() {
		t.Fatal("未接通时 can_send_* 必须为 false")
	}
	st := s.Status()
	if st["connected"] != false {
		t.Errorf("Status.connected = %v", st["connected"])
	}
	if st["reason"] == "" {
		t.Error("Status 必须给出原因")
	}
	// 空参数校验
	if _, err := s.SendText("", []Segment{{Kind: "text", Text: "hi"}}); err == nil {
		t.Error("空 talker 应报错")
	}
	if _, err := s.SendText("wxid_x", nil); err == nil {
		t.Error("空消息应报错")
	}
}

func TestDetectLoginHex(t *testing.T) {
	if !isHex("6a2f") || !isHex("ABCD") {
		t.Error("合法 hex 应通过")
	}
	if isHex("6g2f") || isHex("") || isHex("zz") {
		t.Error("非法 hex 不应通过")
	}
	// 长度校验由 DetectLogin 负责，isHex 只管字符集
	if !isHex("6a2") {
		t.Error("3 位合法 hex 字符应通过（长度由调用方校验）")
	}
}

// ---- 账号隔离测试 ----

func TestUnattributedFiltered(t *testing.T) {
	src := NewMemPageSource(0)
	// 手工注入：一条有 talker 在会话集合内，一条 talker 未知，一条时间过早
	src.msgs = []Message{
		{LocalID: 1, SvrID: 1, Talker: "wxid_ok", CreateTime: 2000000000},
		{LocalID: 2, SvrID: 2, Talker: "wxid_unknown", CreateTime: 2000000000},
		{LocalID: 3, SvrID: 3, Talker: "wxid_ok", CreateTime: 1000000000},
		{LocalID: 4, SvrID: 4, Talker: "", CreateTime: 2000000000},
	}
	src.sessions = []Session{{Talker: "wxid_ok"}}
	src.floorTime = 1500000000
	src.readyErr = nil
	src.scans = 1
	// 重跑归属判定
	known := map[string]struct{}{}
	for _, s := range src.sessions {
		known[s.Talker] = struct{}{}
	}
	for i := range src.msgs {
		m := &src.msgs[i]
		if m.Talker == "" {
			m.Unattributed = true
			continue
		}
		if _, ok := known[m.Talker]; !ok {
			m.Unattributed = true
			continue
		}
		if src.floorTime > 0 && m.CreateTime < src.floorTime {
			m.Unattributed = true
		}
	}

	out, _, err := src.ReadNew(Cursor{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("应只推送 1 条，实际 %d 条", len(out))
	}
	if out[0].LocalID != 1 {
		t.Errorf("应推送 LocalID=1，实际 %d", out[0].LocalID)
	}
}

func TestTalkerIndex(t *testing.T) {
	strs := map[string]struct{}{
		"wxid_abc123":     {},
		"123@chatroom":    {},
		"gh_deadbeef0001": {},
		"random string":   {},
		"x":               {},
	}
	idx := buildTalkerIndex(strs)
	if len(idx) != 3 {
		t.Fatalf("索引应有 3 项，实际 %d", len(idx))
	}
	// 反查
	found := ""
	for _, v := range idx {
		if v == "123@chatroom" {
			found = v
		}
	}
	if found != "123@chatroom" {
		t.Error("应能反查到 123@chatroom")
	}
	// 表名长度/前缀校验
	if talkerFromTable("Msg_short", idx) != "" {
		t.Error("短表名应返回空")
	}
	if talkerFromTable("SessionTable", idx) != "" {
		t.Error("非 Msg_ 前缀应返回空")
	}
}

func TestMsgTableName(t *testing.T) {
	ok := "CREATE TABLE Msg_331f69018ce45cfc6b391aa3edc56914(local_id INTEGER"
	if got := msgTableName(ok); got != "Msg_331f69018ce45cfc6b391aa3edc56914" {
		t.Errorf("got %q", got)
	}
	if msgTableName("CREATE TABLE SessionTable(a,b)") != "" {
		t.Error("非 Msg_ 表应返回空")
	}
	if msgTableName("SELECT * FROM Msg_331f69018ce45cfc6b391aa3edc56914") != "" {
		t.Error("非 CREATE TABLE 应返回空")
	}
	if msgTableName("CREATE TABLE Msg_ZZZZ69018ce45cfc6b391aa3edc56914(x)") != "" {
		t.Error("大写 hex 应被拒（微信一律小写）")
	}
}

// TestFloorTimeExemptsBuiltin 系统会话不受时间下限约束。
//
// 实测依据：换号后 filehelper 里的腾讯新闻推送保留了换号前的时间戳，
// 按时间过滤会把这 4 条全判成"别的账号的"。系统会话不随账号迁移，
// 必须豁免。
func TestFloorTimeExemptsBuiltin(t *testing.T) {
	for _, name := range []string{"filehelper", "weixin", "newsapp"} {
		if _, ok := builtinTalkers[name]; !ok {
			t.Errorf("%q 应在 builtinTalkers 里（豁免逻辑依赖它）", name)
		}
	}
	// 普通好友不能豁免
	if _, ok := builtinTalkers["wxid_sample_user0001"]; ok {
		t.Error("普通 wxid 不应在 builtinTalkers 里")
	}
	if _, ok := builtinTalkers["123@chatroom"]; ok {
		t.Error("群不应在 builtinTalkers 里")
	}
}
