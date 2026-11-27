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
	// 以下仅用于诊断
	debugTables  []string
	debugTalkers map[string]string
	scans        int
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
	msgTable := map[int64]string{}     // svrID/localID → 表名
	msgTalker := map[int64]string{}    // svrID/localID → 邻域唯一 talker（回退）
	allTables := map[string]struct{}{} // 全内存出现过的所有 Msg_<md5>
	// Name2Id: rowid → user_name（多值，按库分离）。
	//
	// 实测：内存里有两个库的 Name2Id：
	//   消息库   rid=1 filehelper(0)          rid=2 wxid_xxx(0)
	//   会话库   rid=1 wxid_xxx(1)            rid=3 filehelper(1)
	// 即**消息库的 is_session 全为 0，会话库的全为 1**。
	// 消息表的 real_sender_id 引用的是消息库那份，所以必须按
	// is_session 分桶，否则 rowid=1 会被会话库覆盖成错的 talker。
	name2idMsg := map[int64]map[string]struct{}{} // is_session=0 库
	name2idSes := map[int64]map[string]struct{}{} // is_session=1 库

	skipped, err := readMem(m.pid, func(addr uint64, data []byte) bool {
		// 先从整块原始内存里广撒网收集 talker 候选。
		//
		// 只从 b-tree record 里收集是不够的：系统会话名（filehelper / weixin /
		// newsapp）会出现在非 b-tree 结构里（如会话索引、FTS aux 表），
		// 漏掉它们会导致对应消息表无法反查 talker。
		_ = collectRawTalkers(data, strPool)
		collectMsgTables(data, allTables)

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
			// 页邻域 talker：消息页自身不含 schema，但紧邻的数据结构
			// （会话索引、Name2Id 副本）常带有本页所属会话的 talker。
			nearTalkers := collectRawTalkers(neighborhood(data, i), nil)
			// 页内 talker 候选：消息页自身不含 schema（实测），
			// 但同一页的其它结构里往往带着本页所属会话的 talker。
			pageTalkers := map[string]struct{}{}
			for _, cell := range cells {
				raw := cell[1].([]byte)
				for _, st := range schemaStrings(raw) {
					strPool[st] = struct{}{}
					if pageTable == "" {
						pageTable = msgTableName(st)
					}
					if looksLikeTalker(st) {
						pageTalkers[st] = struct{}{}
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
						// 邻域 talker 去重后唯一 → 记为该消息会话候选。
						uniq := map[string]struct{}{}
						for _, t := range nearTalkers {
							if looksLikeTalker(t) {
								uniq[t] = struct{}{}
							}
						}
						for t := range pageTalkers {
							uniq[t] = struct{}{}
						}
						if len(uniq) == 1 {
							for t := range uniq {
								msgTalker[key] = t
							}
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
					// Name2Id 的 rowid 是消息表 real_sender_id 的外键。
					// 按 is_session 分桶：消息表引用的是 is_session=0 那份。
					rid := cell[0].(int64)
					bucket := name2idMsg
					if sess, ok := vals[1].(int64); ok && sess != 0 {
						bucket = name2idSes
					}
					if bucket[rid] == nil {
						bucket[rid] = map[string]struct{}{}
					}
					bucket[rid][c.UserName] = struct{}{}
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

	// 会话白名单：只有出现在本账号会话/联系人/群里的 talker 才可信。
	knownSet := make(map[string]struct{}, len(sessions)+len(contacts)+len(groups))
	for _, s := range sessions {
		knownSet[s.Talker] = struct{}{}
	}
	for _, c := range contacts {
		knownSet[c.UserName] = struct{}{}
	}
	for _, g := range groups {
		knownSet[g.UserName] = struct{}{}
	}

	// 阶段二：用 md5 索引回填 talker
	talkerIdx := buildTalkerIndex(strPool)
	m.debugTalkers = talkerIdx
	var tblList []string
	for t := range allTables {
		tblList = append(tblList, t+" -> "+talkerFromTable(t, talkerIdx))
	}
	m.debugTables = tblList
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
		// IsSender：消息的发送者是不是本账号。
		// 判据 = real_sender_id 在消息库 Name2Id 里是否指向本账号 wxid。
		// 这是唯一可靠的判据：内容前缀、Talker 都推不出来。
		if w := m.login.WxID; w != "" {
			if cands, ok := name2idMsg[msgs[i].RealSenderID]; ok && len(cands) == 1 {
				for s := range cands {
					msgs[i].IsSender = s == w
				}
			}
		}

		// 回退零（最可靠）：real_sender_id → Name2Id → talker。
		//
		// 规则（实测）：real_sender_id 是本条消息的发送者。
		//   · 发送者 == 本账号  → 会话是接收方（无法从单条消息推出，跳过）
		//   · 发送者 != 本账号  → 会话就是发送者（私聊），或群里某人（群聊）
		// 因此只有"别人发给我的私聊"能直接定论；其余仍需表名/白名单。
		if msgs[i].Talker == "" {
			if cands, ok := name2idMsg[msgs[i].RealSenderID]; ok && len(cands) == 1 {
				for sender := range cands {
					if sender != m.login.WxID && looksLikeTalker(sender) &&
						!strings.Contains(sender, "@chatroom") {
						// 白名单 = 会话表 ∪ 联系人 ∪ 群 ∪ 系统内置会话。
						// filehelper/weixin/newsapp 这类内置会话不会出现在
						// SessionTable 里，但它们是合法且固定的。
						_, known := knownSet[sender]
						if !known {
							_, known = builtinTalkers[sender]
						}
						if known {
							msgs[i].Talker = sender
						}
					}
				}
			}
		}
		// 回退一：同页唯一 talker（页内结构携带）。
		if msgs[i].Talker == "" {
			if t, ok := msgTalker[key]; ok {
				if looksLikeTalker(t) {
					msgs[i].Talker = t
				}
			}
		}
		// 回退二：未归属的消息，如果"候选表"只剩一张，且该表能反查 talker，
		// 就认定它属于该表。
		//
		// 候选表 = 全部 Msg_ 表 − 已被其它消息明确占用的表。
		// 这条规则有实测依据：微信每会话一张消息表，同一次扫描里
		// 若只有一个会话产生了可读消息，剩余消息必然属于它。
		if msgs[i].Talker == "" {
			free := make(map[string]struct{}, len(allTables))
			for tn := range allTables {
				free[tn] = struct{}{}
			}
			for j := range msgs {
				if j == i || msgs[j].Talker == "" {
					continue
				}
				k := msgs[j].SvrID
				if k == 0 {
					k = msgs[j].LocalID
				}
				if tn, ok := msgTable[k]; ok {
					delete(free, tn)
				}
			}
			if len(free) == 1 {
				for tn := range free {
					if t := talkerFromTable(tn, talkerIdx); t != "" {
						msgs[i].Talker = t
					}
				}
			}
		}
	}

	// 阶段三：会话白名单过滤。
	//
	// 内存里可能残留**其它账号**的解密页（实测：退出大号登录小号后，
	// 大号页仍在进程内存）。若消息的 talker 不在当前账号的会话集合中，
	// 一律标记 Unattributed，由上层拒绝推送。
	dropCount := 0
	for i := range msgs {
		if msgs[i].Talker == "" {
			msgs[i].Unattributed = true
			dropCount++
			continue
		}
		_, known := knownSet[msgs[i].Talker]
		if !known {
			_, known = builtinTalkers[msgs[i].Talker]
		}
		if !known {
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
	// v[4] = real_sender_id（Name2Id.rowid 外键），不是发送者名字。
	// 之前误用 v[11]（source 列）当 SenderName，已修正。
	msg.RealSenderID = toI64(v[4])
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
	// Name2Id 的 user_name 包含系统会话（filehelper / weixin / newsapp），
	// 它们没有 wxid_/gh_ 前缀，但必须进来，否则 real_sender_id 无法反查。
	if !looksLikeTalker(s) {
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
		// 会话 talker 的四种形态（实测）：
		//   1. wxid_xxx          普通用户
		//   2. 123@chatroom      群
		//   3. gh_xxx            公众号
		//   4. 系统内置标识       filehelper / weixin / newsapp / fmessage / floatbottle
		// 第 4 类是固定短名，必须显式列入，否则对应消息表无法归属。
		if !looksLikeTalker(s) {
			continue
		}
		sum := md5.Sum([]byte(s))
		idx[hex.EncodeToString(sum[:])] = s
	}
	return idx
}

// 系统内置会话标识（实测存在于小号消息表：Msg_<md5> 反查得到）。
var builtinTalkers = map[string]struct{}{
	"filehelper":    {}, // 文件传输助手
	"weixin":        {}, // 微信团队
	"newsapp":       {}, // 腾讯新闻
	"fmessage":      {}, // 朋友推荐消息
	"floatbottle":   {}, // 漂流瓶
	"medianote":     {}, // 语音记事本
	"qqmail":        {}, // QQ 邮箱提醒
	"tmessage":      {}, // 腾讯微博
	"qmessage":      {}, // QQ 离线消息
	"qqsync":        {}, // QQ 通讯录助手
	"weibo":         {}, // 微博
	"notifymessage": {}, // 服务通知
	"openim":        {}, // 企业微信 openim 后缀标记
}

// collectRawTalkers 从原始内存块中提取可能是 talker 的字符串。
//
// 判据刻意放松：只要形态像（前缀/后缀/长度），就进池，用于 md5 反查。
// 反查本身是强约束（必须 md5 完全匹配表名后缀），所以放宽收集不会引入误判。
func collectRawTalkers(data []byte, pool map[string]struct{}) []string {
	var out []string
	const minLen, maxLen = 4, 128
	for i := 0; i < len(data); i++ {
		c := data[i]
		// 只接受 [A-Za-z0-9_@.-]，这是实测所有 talker 的字符集
		if !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') &&
			!(c >= '0' && c <= '9') && c != '_' && c != '@' && c != '.' && c != '-' {
			continue
		}
		j := i
		for j < len(data) && j-i < maxLen {
			c := data[j]
			if !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') &&
				!(c >= '0' && c <= '9') && c != '_' && c != '@' && c != '.' && c != '-' {
				break
			}
			j++
		}
		if j-i >= minLen {
			s := string(data[i:j])
			if pool != nil {
				pool[s] = struct{}{}
			}
			out = append(out, s)
		}
		i = j
	}
	return out
}

// looksLikeTalker 判断字符串是否可能是会话 talker。
func looksLikeTalker(s string) bool {
	if len(s) < 4 || len(s) > 128 {
		return false
	}
	if _, ok := builtinTalkers[s]; ok {
		return true
	}
	return strings.HasPrefix(s, "wxid_") ||
		strings.HasPrefix(s, "gh_") ||
		strings.Contains(s, "@chatroom")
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

// collectMsgTables 从原始内存里收集所有 Msg_<32 hex> 表名。
func collectMsgTables(data []byte, out map[string]struct{}) {
	const prefix = "Msg_"
	for i := 0; i+len(prefix)+32 <= len(data); i++ {
		if data[i] != 'M' || data[i+1] != 's' || data[i+2] != 'g' || data[i+3] != '_' {
			continue
		}
		h := data[i+4 : i+4+32]
		ok := true
		for _, c := range h {
			if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
				ok = false
				break
			}
		}
		if ok {
			out[string(data[i:i+4+32])] = struct{}{}
		}
	}
}

// MessageInfo 是消息归属诊断信息。
type MessageInfo struct {
	LocalID int64
	SvrID   int64
	Talker  string
	Unattr  bool
	Text    string
}

// DebugAttribution 返回消息归属诊断信息（供排查用，正常流程不调用）。
func (m *MemPageSource) DebugAttribution() map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]any{}
	var rows []MessageInfo
	for _, msg := range m.msgs {
		text := ""
		if len(msg.Segments) > 0 {
			text = msg.Segments[0].Text
		}
		rows = append(rows, MessageInfo{msg.LocalID, msg.SvrID, msg.Talker, msg.Unattributed, text})
	}
	out["messages"] = rows
	var sess []string
	for _, s := range m.sessions {
		sess = append(sess, s.Talker)
	}
	out["sessions"] = sess
	out["tables"] = m.debugTables
	out["talker_count"] = len(m.debugTalkers)
	var tk []string
	for k := range m.debugTalkers {
		if k == "filehelper" || k == "weixin" || k == "newsapp" {
			tk = append(tk, k)
		}
	}
	out["builtin_found"] = tk
	return out
}

// neighborhood 返回 pg 起始位置前后各 scope 字节的窗口（在同一次读入的 data 内）。
// 用途：消息页本身不含所属会话信息，紧邻的结构里往往有。
func neighborhood(data []byte, at int) []byte {
	const scope = 512
	lo := at - scope
	if lo < 0 {
		lo = 0
	}
	hi := at + sqlPageSize + scope
	if hi > len(data) {
		hi = len(data)
	}
	return data[lo:hi]
}
