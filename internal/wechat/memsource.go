package wechat

// MemPageSource：从微信进程内存中读取**已解密**的 SQLite 页，重建消息视图。
//
// 依据（实测）：微信运行时会把解密后的页缓存在进程中（WCDB 页缓存 / 堆副本），
// 这些页是本进程真实数据的权威副本，无需 SQLCipher 密钥。
//
// 页识别不依赖 4096 对齐（微信把页复制进堆时会错位），而是用**内容自洽性**：
//   [0]=0x0D 表叶子 | 0x0A 索引叶子 | 0x05 表内部 | 0x02 索引内部
//   ncell = BE16[3:5]，cell ptr array 从 8 开始，content_start = BE16[5:7]
//   约束：8 + ncell*2 <= content_start <= 4096，且每个 cell 偏移落在 [content_start,4096)
//
// 消息表 schema（实测 DDL）：
//   Msg_<md5(talker)>(local_id PK, server_id, local_type, sort_seq, real_sender_id,
//     create_time, status, upload_status, download_status, server_seq,
//     origin_source, source, message_content, compress_content, packed_info_data,
//     WCDB_CT_message_content, WCDB_CT_source)

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ---- SQLite 页解析 ----

const sqlPageSize = 4096

// varint 解码（SQLite 大端 7-bit 变长）
func sqlVarint(buf []byte, i int) (uint64, int, bool) {
	var v uint64
	for k := 0; k < 9; k++ {
		if i+k >= len(buf) {
			return 0, i, false
		}
		b := buf[i+k]
		v = (v << 7) | uint64(b&0x7F)
		if b&0x80 == 0 {
			return v, i + k + 1, true
		}
	}
	return 0, i, false
}

// plausibleBTreePage 判定一个 4096 窗口是否为自洽 b-tree 页。
func plausibleBTreePage(pg []byte) bool {
	if len(pg) != sqlPageSize {
		return false
	}
	t := pg[0]
	if t != 0x0D && t != 0x0A && t != 0x05 && t != 0x02 {
		return false
	}
	ncell := int(binary.BigEndian.Uint16(pg[3:5]))
	if ncell == 0 || ncell > 600 {
		return false
	}
	cs := int(binary.BigEndian.Uint16(pg[5:7]))
	if cs == 0 {
		cs = 65536
	}
	if 8+ncell*2 > cs || cs > sqlPageSize {
		return false
	}
	for c := 0; c < ncell; c++ {
		off := int(binary.BigEndian.Uint16(pg[8+2*c : 10+2*c]))
		if off < cs || off >= sqlPageSize {
			return false
		}
	}
	return true
}

// leafCells 返回表叶子页的 [(rowid, payload)]。
func leafCells(pg []byte) [][2]interface{} {
	if len(pg) != sqlPageSize || pg[0] != 0x0D {
		return nil
	}
	ncell := int(binary.BigEndian.Uint16(pg[3:5]))
	var out [][2]interface{}
	for c := 0; c < ncell; c++ {
		off := int(binary.BigEndian.Uint16(pg[8+2*c : 10+2*c]))
		plen, i, ok := sqlVarint(pg, off)
		if !ok {
			continue
		}
		rowid, j, ok := sqlVarint(pg, i)
		if !ok {
			continue
		}
		end := j + int(plen)
		if end > len(pg) {
			end = len(pg)
		}
		out = append(out, [2]interface{}{int64(rowid), pg[j:end]})
	}
	return out
}

// sqlRecord 解析 record，返回字段（nil / int64 / float64 / []byte）。
func sqlRecord(payload []byte) []interface{} {
	hlen, i, ok := sqlVarint(payload, 0)
	if !ok || int(hlen) > len(payload) {
		return nil
	}
	var types []uint64
	for i < int(hlen) {
		t, ni, ok := sqlVarint(payload, i)
		if !ok {
			return nil
		}
		types = append(types, t)
		i = ni
	}
	off := int(hlen)
	vals := make([]interface{}, 0, len(types))
	for _, t := range types {
		var n int
		switch {
		case t == 0:
			vals = append(vals, nil)
			continue
		case t >= 1 && t <= 4:
			n = int(t)
			if off+n > len(payload) {
				return nil
			}
			v := int64(0)
			for k := 0; k < n; k++ {
				v = v<<8 | int64(payload[off+k])
			}
			// 符号扩展
			shift := uint(64 - 8*n)
			v = v << shift >> shift
			vals = append(vals, v)
		case t == 5:
			n = 6
			if off+n > len(payload) {
				return nil
			}
			v := int64(0)
			for k := 0; k < n; k++ {
				v = v<<8 | int64(payload[off+k])
			}
			vals = append(vals, v)
		case t == 6:
			n = 8
			if off+n > len(payload) {
				return nil
			}
			vals = append(vals, int64(binary.BigEndian.Uint64(payload[off:off+8])))
		case t == 7:
			n = 8
			if off+n > len(payload) {
				return nil
			}
			vals = append(vals, int64(binary.BigEndian.Uint64(payload[off:off+8])))
		case t == 8:
			vals = append(vals, int64(0))
			continue
		case t == 9:
			vals = append(vals, int64(1))
			continue
		case t >= 12:
			n = int(t-12) / 2
			if off+n > len(payload) {
				return nil
			}
			vals = append(vals, payload[off:off+n])
		default:
			return nil
		}
		off += n
	}
	return vals
}

// ---- 进程内存读取 ----

type memRegion struct{ start, end uint64 }

func readProcMaps(pid int) ([]memRegion, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/maps", pid))
	if err != nil {
		return nil, err
	}
	var out []memRegion
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		f := bytes.Fields(line)
		if len(f) < 2 {
			continue
		}
		if len(f) > 1 && f[1][0] != 'r' {
			continue
		}
		var s, e uint64
		if _, err := fmt.Sscanf(string(f[0]), "%x-%x", &s, &e); err != nil {
			continue
		}
		out = append(out, memRegion{s, e})
	}
	return out, nil
}

// readMem 按 map 边界读取，EIO 时按 64KB 细分；跳过区段会计入 skipped。
func readMem(pid int, fn func(addr uint64, data []byte) bool) (skipped uint64, err error) {
	f, err := os.Open(fmt.Sprintf("/proc/%d/mem", pid))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	regions, err := readProcMaps(pid)
	if err != nil {
		return 0, err
	}
	const chunk = 4 << 20
	buf := make([]byte, chunk)
	for _, r := range regions {
		for off := r.start; off < r.end; {
			want := uint64(chunk)
			if r.end-off < want {
				want = r.end - off
			}
			n, e := f.ReadAt(buf[:want], int64(off))
			if e != nil {
				// 细分重试
				const subSz = 64 << 10
				for k := uint64(0); k < want; k += subSz {
					mm := uint64(subSz)
					if want-k < mm {
						mm = want - k
					}
					n2, e2 := f.ReadAt(buf[:mm], int64(off+k))
					if e2 != nil || n2 == 0 {
						skipped += mm
						continue
					}
					if !fn(off+k, buf[:n2]) {
						return skipped, nil
					}
				}
				off += want
				continue
			}
			if n > 0 && !fn(off, buf[:n]) {
				return skipped, nil
			}
			off += want
		}
	}
	return skipped, nil
}

// ---- MemPageSource ----

// MemPageSource 从微信进程内存中读出消息/联系人/会话。
type MemPageSource struct {
	pid int

	mu           sync.RWMutex
	msgs         []Message
	contacts     []Contact
	groups       []Contact
	sessions     []Session
	login        LoginInfo
	readyErr     error
	lastScan     time.Time
	skipped      uint64
	unattributed int
	// floorTime 是本账号数据目录的创建时间（秒）。
	// 早于它的消息必然属于别的账号（微信不会把旧账号消息写进新库）。
	floorTime int64
	scans     int
}

func NewMemPageSource(pid int) *MemPageSource {
	return &MemPageSource{pid: pid, readyErr: ErrNotReady}
}

func (m *MemPageSource) PID() int { return m.pid }

// Scan 扫一次进程内存并重建视图。
func (m *MemPageSource) Scan() error {
	if m.pid <= 0 {
		return fmt.Errorf("wechat: pid 未设置")
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", m.pid)); err != nil {
		return fmt.Errorf("wechat: 进程 %d 不存在: %w", m.pid, err)
	}

	var msgs []Message
	var contacts, groups []Contact
	var sessions []Session
	seenMsg := map[int64]bool{}
	seenContact := map[string]bool{}
	seenSession := map[string]bool{}
	profileByName := map[string]Contact{}
	// 阶段一收集所有候选 talker 字符串，扫描结束后建 md5 索引，
	// 再回填每条消息的 Talker（表名 = Msg_<md5(talker)>）。
	strPool := map[string]struct{}{}
	msgTable := map[int64]string{} // svrID/localID → 表名

	skipped, err := readMem(m.pid, func(addr uint64, data []byte) bool {
		// 内容驱动扫描：找 0x0D 叶子页起点
		for i := 0; i+sqlPageSize <= len(data); i++ {
			if data[i] != 0x0D {
				continue
			}
			pg := data[i : i+sqlPageSize]
			if !plausibleBTreePage(pg) {
				continue
			}
			cells := leafCells(pg)
			pageTable := ""
			for _, cell := range cells {
				raw := cell[1].([]byte)
				for _, st := range schemaStrings(raw) {
					strPool[st] = struct{}{}
					if pageTable == "" {
						pageTable = msgTableName(st)
					}
				}
			}
			for _, cell := range cells {
				vals := sqlRecord(cell[1].([]byte))
				if vals == nil {
					continue
				}
				if msg, ok := asWeChatMessage(vals, cell[0].(int64)); ok {
					key := msg.SvrID
					if key == 0 {
						key = msg.LocalID
					}
					if !seenMsg[key] {
						seenMsg[key] = true
						msgs = append(msgs, msg)
						if pageTable != "" {
							msgTable[key] = pageTable
						}
					}
					continue
				}
				if c, ok := asContactProfile(vals); ok {
					key := c.UserName
					if prev, exists := profileByName[key]; !exists || (prev.NickName == "" && c.NickName != "") {
						if !exists {
							seenContact[key] = true
						}
						profileByName[key] = c
					}
					continue
				}
				if c, ok := asName2Id(vals); ok {
					if !seenContact[c.UserName] {
						seenContact[c.UserName] = true
						if c.IsGroup {
							groups = append(groups, c)
						} else if c.IsFriend {
							contacts = append(contacts, c)
						}
					}
					continue
				}
				if s, ok := asSession(vals); ok {
					if !seenSession[s.Talker] {
						seenSession[s.Talker] = true
						sessions = append(sessions, s)
						if bytes.Contains([]byte(s.Talker), []byte("@chatroom")) && !seenContact[s.Talker] {
							seenContact[s.Talker] = true
							groups = append(groups, asGroupSession(s.Talker))
						}
					}
				}
			}
		}
		return true
	})

	// 阶段二：用 md5 索引回填 talker
	talkerIdx := buildTalkerIndex(strPool)
	for i := range msgs {
		key := msgs[i].SvrID
		if key == 0 {
			key = msgs[i].LocalID
		}
		if tn, ok := msgTable[key]; ok {
			if t := talkerFromTable(tn, talkerIdx); t != "" {
				msgs[i].Talker = t
			}
		}
	}

	// 阶段三：会话白名单过滤。
	//
	// 内存里可能残留**其它账号**的解密页（实测：退出大号登录小号后，
	// 大号页仍在进程内存）。若消息的 talker 不在当前账号的会话集合中，
	// 一律标记 Unattributed，由上层拒绝推送。
	known := make(map[string]struct{}, len(sessions)+len(contacts)+len(groups))
	for _, s := range sessions {
		known[s.Talker] = struct{}{}
	}
	for _, c := range contacts {
		known[c.UserName] = struct{}{}
	}
	for _, g := range groups {
		known[g.UserName] = struct{}{}
	}
	dropCount := 0
	for i := range msgs {
		if msgs[i].Talker == "" {
			msgs[i].Unattributed = true
			dropCount++
			continue
		}
		if _, ok := known[msgs[i].Talker]; !ok {
			msgs[i].Unattributed = true
			dropCount++
			continue
		}
		// 时间下限：早于本账号数据目录创建时间的消息不可能属于本账号。
		if m.floorTime > 0 && msgs[i].CreateTime < m.floorTime {
			msgs[i].Unattributed = true
			dropCount++
		}
	}

	// 合并 profile（昵称/头像）到 contacts/groups
	for name, p := range profileByName {
		if p.IsGroup {
			found := false
			for i := range groups {
				if groups[i].UserName == name {
					groups[i].NickName = p.NickName
					groups[i].Avatar = p.Avatar
					found = true
					break
				}
			}
			if !found {
				groups = append(groups, p)
			}
			continue
		}
		found := false
		for i := range contacts {
			if contacts[i].UserName == name {
				contacts[i].NickName = p.NickName
				contacts[i].Avatar = p.Avatar
				found = true
				break
			}
		}
		if !found && p.IsFriend {
			contacts = append(contacts, p)
		}
	}
	// 本账号昵称：profile 中 [1]==登录 wxid 的那条
	selfNick := m.login.Nickname
	if p, ok := profileByName[m.login.WxID]; ok && p.NickName != "" {
		selfNick = p.NickName
	}

	m.mu.Lock()
	if selfNick != "" {
		m.login.Nickname = selfNick
	}
	m.skipped = skipped
	m.unattributed = dropCount
	m.scans++
	m.lastScan = time.Now()
	if err != nil {
		m.readyErr = err
		m.mu.Unlock()
		return err
	}
	if len(msgs) == 0 && m.scans > 1 {
		// 首次可能为空（尚未加载），多次为空才算失败
		m.readyErr = fmt.Errorf("wechat: 内存中未找到消息页（可能未登录或未打开会话）")
	} else {
		m.readyErr = nil
	}
	sort.Slice(msgs, func(i, j int) bool {
		if msgs[i].CreateTime != msgs[j].CreateTime {
			return msgs[i].CreateTime < msgs[j].CreateTime
		}
		return msgs[i].LocalID < msgs[j].LocalID
	})
	m.msgs = msgs
	m.contacts = contacts
	m.groups = groups
	m.sessions = sessions
	m.mu.Unlock()
	return nil
}

func containsChat(s string) bool {
	return len(s) > 5 && (bytes.Contains([]byte(s), []byte("@chatroom")) ||
		bytes.HasPrefix([]byte(s), []byte("gh_")))
}

// asWeChatMessage 识别 Msg_ 表记录。
//
// 实测列序（17 列，与 DDL 一致，local_id 在 record 里是 NULL 占位）：
//
//	[0] local_id(NULL,真实值看 cell rowid) [1] server_id [2] local_type
//	[3] sort_seq(毫秒) [4] real_sender_id [5] create_time(秒) [6] status
//	[7] upload_status [8] download_status [9] server_seq [10] origin_source
//	[11] source [12] message_content [13] compress_content [14] packed_info_data
//	[15] WCDB_CT_message_content [16] WCDB_CT_source
func asWeChatMessage(v []interface{}, rowid int64) (Message, bool) {
	if len(v) < 13 {
		return Message{}, false
	}
	ct, ok := v[5].(int64)
	if !ok || ct < 1500000000 || ct > 2100000000 {
		return Message{}, false
	}
	mc, ok := v[12].([]byte)
	if !ok {
		return Message{}, false
	}
	msg := Message{
		LocalID:    rowid,
		SvrID:      toI64(v[1]),
		Type:       MsgType(toI64(v[2])),
		CreateTime: ct,
		Content:    string(mc),
	}
	if len(v) > 11 {
		if b, ok := v[11].([]byte); ok {
			msg.SenderName = string(b)
		}
	}
	if segs, _, ok := Normalize(msg); ok {
		msg.Segments = segs
	} else {
		msg.Segments = []Segment{{Kind: "text", Text: msg.Content}}
	}
	return msg, true
}

// asName2Id 识别 Name2Id(user_name TEXT PK, is_session INT)。
func asName2Id(v []interface{}) (Contact, bool) {
	if len(v) != 2 {
		return Contact{}, false
	}
	name, ok := v[0].([]byte)
	if !ok || len(name) < 4 || len(name) > 128 {
		return Contact{}, false
	}
	s := string(name)
	if !bytes.HasPrefix(name, []byte("wxid_")) &&
		!bytes.Contains(name, []byte("@chatroom")) &&
		!bytes.HasPrefix(name, []byte("gh_")) {
		return Contact{}, false
	}
	if _, ok := v[1].(int64); !ok {
		return Contact{}, false
	}
	c := Contact{UserName: s}
	switch {
	case bytes.Contains(name, []byte("@chatroom")):
		c.IsGroup = true
	case bytes.HasPrefix(name, []byte("wxid_")):
		c.IsFriend = true
	}
	return c, true
}

// asSession 识别 SessionTable 行。
// 实测 19 列：[0] username [1..6] 计数/标志 [7] summary [8] draft [9] 标志
//
//	[10] sort_timestamp [11] update_time [12] 未知时间 [13] unread_count?
//	[14] last_msg_local_type [15] 标志 [16] last_sender [17] 扩展 [18] 标志
func asSession(v []interface{}) (Session, bool) {
	if len(v) != 19 {
		return Session{}, false
	}
	name, ok := v[0].([]byte)
	if !ok || len(name) < 4 || len(name) > 128 {
		return Session{}, false
	}
	if !bytes.HasPrefix(name, []byte("wxid_")) &&
		!bytes.Contains(name, []byte("@chatroom")) &&
		!bytes.HasPrefix(name, []byte("gh_")) {
		return Session{}, false
	}
	s := Session{Talker: string(name)}
	if b, ok := v[7].([]byte); ok {
		s.Nickname = string(b) // 实际是摘要文本，无联系人信息时作预览
	}
	if t, ok := v[10].(int64); ok && t > 1500000000 {
		s.UpdateTime = t
	}
	if n, ok := v[13].(int64); ok && n > 0 && n < 100000 {
		s.Unread = int(n)
	}
	return s, true
}

// talkerFromTable 用 md5(talker) 反查消息表归属。
//
// WeChat 的消息表命名规则：Msg_<md5(talker)>，实测命中 gh_* / @chatroom / wxid_*。
// 反查方法：在本次扫描收集到的全部字符串里找 md5 匹配项。
// 找不到时返回空串（调用方必须显式处理"未知归属"，不能瞎猜）。
func talkerFromTable(table string, candidates map[string]string) string {
	const pfx = "Msg_"
	if len(table) != len(pfx)+32 || table[:4] != pfx {
		return ""
	}
	return candidates[table[4:]]
}

// buildTalkerIndex 建立 md5(talker) → talker 的索引。
func buildTalkerIndex(strs map[string]struct{}) map[string]string {
	idx := make(map[string]string, len(strs))
	for s := range strs {
		if len(s) < 4 || len(s) > 128 {
			continue
		}
		if !strings.HasPrefix(s, "wxid_") &&
			!strings.Contains(s, "@chatroom") &&
			!strings.HasPrefix(s, "gh_") {
			continue
		}
		sum := md5.Sum([]byte(s))
		idx[hex.EncodeToString(sum[:])] = s
	}
	return idx
}

// asContactProfile 识别联系人/群资料表（22 列）。
// 实测列序：[0] NULL [1] user_name [2] 类型(1=好友 8=其他) [3..10] 别名/备注
//
//	[11] 昵称 [12..13] 拼音 [14][15] 头像URL [16..19] 扩展 [20] 压缩blob [21] 标志
func asContactProfile(v []interface{}) (Contact, bool) {
	if len(v) != 22 {
		return Contact{}, false
	}
	name, ok := v[1].([]byte)
	if !ok || len(name) < 4 || len(name) > 128 {
		return Contact{}, false
	}
	s := string(name)
	if !bytes.HasPrefix(name, []byte("wxid_")) &&
		!bytes.Contains(name, []byte("@chatroom")) &&
		!bytes.HasPrefix(name, []byte("gh_")) {
		return Contact{}, false
	}
	c := Contact{UserName: s}
	if nick, ok := v[11].([]byte); ok && len(nick) > 0 && len(nick) < 200 {
		c.NickName = string(nick)
	}
	if av, ok := v[14].([]byte); ok && len(av) > 8 && len(av) < 512 {
		c.Avatar = string(av)
	}
	if remark, ok := v[3].([]byte); ok && len(remark) > 0 && len(remark) < 200 {
		c.Remark = string(remark)
	}
	switch {
	case bytes.Contains(name, []byte("@chatroom")):
		c.IsGroup = true
	case bytes.HasPrefix(name, []byte("wxid_")):
		c.IsFriend = true
	}
	return c, true
}

// asGroupSession 从会话行构造群 Contact。
func asGroupSession(name string) Contact {
	return Contact{UserName: name, IsGroup: true}
}

func toI64(v interface{}) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	}
	return 0
}

// ---- Source 接口实现 ----

func (m *MemPageSource) Ready() error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.readyErr
}

func (m *MemPageSource) ReadNew(c Cursor, limit int) ([]Message, Cursor, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.readyErr != nil {
		return nil, c, m.readyErr
	}
	var out []Message
	for _, msg := range m.msgs {
		if msg.LocalID <= c.LocalID {
			continue
		}
		// 归属未知的消息一律不推送：宁可少推，不可错推。
		if msg.Unattributed {
			continue
		}
		out = append(out, msg)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if len(out) > 0 {
		c.LocalID = out[len(out)-1].LocalID
	}
	c.Shard = "mem"
	return out, c, nil
}

func (m *MemPageSource) Login() (LoginInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.readyErr != nil {
		return LoginInfo{}, m.readyErr
	}
	if m.login.WxID == "" {
		return LoginInfo{}, ErrNotReady
	}
	return m.login, nil
}

func (m *MemPageSource) Friends() ([]Contact, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	return append([]Contact(nil), m.contacts...), nil
}

func (m *MemPageSource) Groups() ([]Contact, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	return append([]Contact(nil), m.groups...), nil
}

func (m *MemPageSource) GroupMembers(g string) ([]Contact, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	// 群成员来自消息 sender，暂返回空（members 表未在内存命中时如实返回空）
	return nil, fmt.Errorf("%w: 群成员表未在内存中命中", ErrNotReady)
}

func (m *MemPageSource) Sessions() ([]Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.readyErr != nil {
		return nil, m.readyErr
	}
	return append([]Session(nil), m.sessions...), nil
}

// Stats 返回扫描统计（健康检查用）。
func (m *MemPageSource) Stats() map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return map[string]interface{}{
		"scans":          m.scans,
		"messages":       len(m.msgs),
		"contacts":       len(m.contacts),
		"groups":         len(m.groups),
		"sessions":       len(m.sessions),
		"skipped_bytes":  m.skipped,
		"unattributed":   m.unattributed,
		"floor_time":     m.floorTime,
		"last_scan_unix": m.lastScan.Unix(),
	}
}

// SetLogin 设置登录账号（由上层从数据目录名或配置注入）。
func (m *MemPageSource) SetLogin(wxid, nickname string) {
	m.mu.Lock()
	m.login = LoginInfo{WxID: wxid, Nickname: nickname}
	m.mu.Unlock()
}

// FindWeChatPID 查找持有微信数据目录的主进程。
func FindWeChatPID() int {
	entries, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		return 0
	}
	for _, p := range entries {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if bytes.HasPrefix(b, []byte("/usr/bin/wechat")) || bytes.HasPrefix(b, []byte("/opt/wechat/wechat")) {
			pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
			if pid > 0 {
				return pid
			}
		}
	}
	return 0
}

var _ Source = (*MemPageSource)(nil)

// schemaStrings 从一条 record 里提取所有可打印的 UTF-8 字符串（用于收集 talker 候选）。
func schemaStrings(raw []byte) []string {
	var out []string
	i := 0
	for i < len(raw) {
		// 找一段连续可打印 ASCII / UTF-8
		c := raw[i]
		if c < 0x20 || c == 0x7F {
			i++
			continue
		}
		j := i
		for j < len(raw) && raw[j] >= 0x20 && raw[j] != 0x7F {
			j++
		}
		if j-i >= 4 && j-i <= 128 && utf8.Valid(raw[i:j]) {
			seg := string(raw[i:j])
			// 只要形如 talker 的片段
			if strings.HasPrefix(seg, "wxid_") ||
				strings.Contains(seg, "@chatroom") ||
				strings.HasPrefix(seg, "gh_") ||
				(strings.HasPrefix(seg, "Msg_") && len(seg) == 36) {
				out = append(out, seg)
			}
		}
		i = j + 1
	}
	return out
}

// msgTableName 从 schema SQL 里提取 Msg_<md5> 表名。
func msgTableName(s string) string {
	const marker = "CREATE TABLE "
	if !strings.HasPrefix(s, marker) {
		return ""
	}
	rest := s[len(marker):]
	if len(rest) > 36 && rest[:4] == "Msg_" && isHexLower(rest[4:36]) {
		return rest[:36]
	}
	return ""
}

func isHexLower(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// SetFloorTime 设置"本账号最早可能的消息时间"。
//
// 依据：微信退出 A 账号登录 B 账号时，A 的**解密页可能仍驻留在进程内存**，
// 全内存扫描会把两者混在一起。B 账号的库是新建的，因此任何早于
// B 账号数据目录创建时间的消息，都不可能是 B 的。
//
// t==0 表示不作限制（例如无法确定创建时间的场景）。
func (m *MemPageSource) SetFloorTime(t int64) {
	m.mu.Lock()
	m.floorTime = t
	m.mu.Unlock()
}

// StartAutoScan 启动后台周期扫描。
//
// MemPageSource 读的是微信进程内存里的页；只有当微信把新页读进来，
// 我们才能看见。所以必须周期性重扫（不能只扫一次）。
//
// 间隔取舍：太短会持续占用 CPU（每次全内存扫描约 1-3 秒、1.3 GB）；
// 太长会漏掉短暂存在的页。默认 15 秒，可按需调整。
func (m *MemPageSource) StartAutoScan(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// 扫描失败不致命：微信可能正在 GC 或进程刚重启。
				// 只记录错误，保持上一份快照可用（readyErr 由 Scan 内部维护）。
				_ = m.Scan()
			}
		}
	}()
}
