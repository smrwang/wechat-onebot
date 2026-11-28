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
	"log"
	"os"
	"path/filepath"
	"regexp"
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

type memRegion struct {
	start, end uint64
	perms      string
	name       string
}

func (r memRegion) size() uint64 { return r.end - r.start }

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
		if f[1][0] != 'r' {
			continue // 不可读的映射直接排除
		}
		var s, e uint64
		if _, err := fmt.Sscanf(string(f[0]), "%x-%x", &s, &e); err != nil {
			continue
		}
		name := ""
		if len(f) >= 6 {
			name = string(f[5])
		}
		out = append(out, memRegion{start: s, end: e, perms: string(f[1]), name: name})
	}
	return out, nil
}

// readMem 按 map 边界读取，EIO 时按 64KB 细分；跳过区段会计入 skipped。
// regionInteresting 判断一个内存映射是否值得扫描。
//
// 判据来自实测：
//
//	· SQLite 页与微信字符串都在可读写的数据段（rw-p）；
//	· r-xp 是可执行代码，不含解密后的表数据；
//	· vvar/vdso/vsyscall 是内核提供的页，永远不含业务数据；
//	· 极小的映射（< 64KB）容不下一个完整 4KB 页 + 邻域上下文。
//
// 保守起见只排除确定无用的类别，不因"看起来像"而放宽。
func regionInteresting(r memRegion) bool {
	if r.size() < 64<<10 {
		return false
	}
	name := r.name
	for _, skip := range []string{"[vvar]", "[vdso]", "[vsyscall]", "[vectors]"} {
		if name == skip {
			return false
		}
	}
	// 只读可执行段
	if strings.Contains(r.perms, "x") && !strings.Contains(r.perms, "w") {
		return false
	}
	return true
}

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
		// 跳过不可能含 SQLite 页/微信字符串的映射：
		// 只读的库代码段（r-xp）里不会有解密后的表数据，
		// vvar/vdso/vsyscall 是内核页，读它们纯浪费系统调用。
		if !regionInteresting(r) {
			continue
		}
		for off := r.start; off < r.end; {
			want := uint64(chunk)
			if r.end-off < want {
				want = r.end - off
			}
			n, e := f.ReadAt(buf[:want], int64(off))
			if e != nil {
				// 整块读失败通常是边界问题（跨 4MB 页帧）。
				// 只对失败块细分成 64KB；仍然失败的整段跳过，
				// 不再逐片重试（实测 478 个映射里有 23 个整段不可读，
				// 逐片重试会白白多出上千次系统调用）。
				const subSz = 64 << 10
				any := false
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
					any = true
					if !fn(off+k, buf[:n2]) {
						return skipped, nil
					}
				}
				if !any {
					// 整块不可读：剩下的同类映射大概率也一样，但不断言
					skipped += want - 0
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
	nick         *NickCache
	// epoch 是数据源世代号：retarget 时自增。
	// 消费者用它判断"游标还能不能用"——换进程后旧游标的比较基准失效。
	epoch uint64
}

func NewMemPageSource(pid int) *MemPageSource {
	return &MemPageSource{pid: pid, readyErr: ErrNotReady, nick: NewNickCache("")}
}

// SetNickCache 挂上持久化昵称缓存。
// dir 为空则退化成内存缓存（测试/诊断用）。
func (m *MemPageSource) SetNickCache(dir string) {
	m.mu.Lock()
	m.nick = NewNickCache(dir)
	m.mu.Unlock()
}

// NickCacheLen 返回持久昵称缓存条目数。
func (m *MemPageSource) NickCacheLen() int {
	m.mu.RLock()
	c := m.nick
	m.mu.RUnlock()
	if c == nil {
		return 0
	}
	return c.Len()
}

func (m *MemPageSource) PID() int { return m.pid }

// Scan 扫一次进程内存并重建视图。
//
// 并发模型（重要）：全程分两个阶段
//
//	阶段 A（无锁）：在局部变量里采集、解析、合并。不碰任何 m.* 字段。
//	阶段 B（单次写锁）：把结果一次性发布到 m.*。
//
// 为什么必须这样：早期版本扫到一半就零星写 m.debugTalkers 等字段，
// 同时又在一处先 RLock 再 Lock —— 前者是数据竞争（race 探针实证），
// 后者是 RWMutex 重入死锁，表现为**进程静默退出**（exit=0、无 panic、
// 无日志），排查代价极高。两者必须一起修：单独把锁外写改到锁内，
// 就会立刻撞上重入死锁。
func (m *MemPageSource) Scan() error {
	// 阶段 A 起点：一次 RLock 取全所需快照，之后谁改都不影响本轮。
	m.mu.RLock()
	pid := m.pid
	loginSnap := m.login
	nk := m.nick
	prevMsgs := m.msgs
	prevContacts := m.contacts
	prevGroups := m.groups
	prevSessions := m.sessions
	prevScans := m.scans
	m.mu.RUnlock()

	// 早退必须写 readyErr。
	//
	// 踩过：这两条 return 原来只返回错误、不记 readyErr，于是
	// /health 永远分不清"没登录"、"微信进程没了"、"缺 SYS_PTRACE" ——
	// 它只会一直显示初始的 ErrNotReady。审计实测：kill 微信后
	// 60s，readyErr 仍是初始值，last_scan_unix 停在上古时间。
	// 运维看到"not ready"根本不知道该查什么。
	if pid <= 0 {
		err := fmt.Errorf("wechat: pid 未设置")
		m.setReadyErr(err)
		return err
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err != nil {
		err = fmt.Errorf("wechat: 进程 %d 不存在: %w", pid, err)
		m.setReadyErr(err)
		return err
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
		collectStringsAndTables(data, strPool, allTables)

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
			if len(cells) == 0 {
				continue
			}
			pageTable := ""
			// 页邻域 talker：消息页自身不含 schema，但紧邻的数据结构
			// （会话索引、Name2Id 副本）常带有本页所属会话的 talker。
			//
			// 惰性调用：neighborhood 是 5KB 的子串扫描，
			// 而 0x0D 在内存里极常见（每个可信页都试一次就是 O(n²)，
			// 实测单次扫描 7s 里 7s 全在用户态）。
			// 先确认这页确实是消息页/含 talker 再收集。
			nearTalkers := []string(nil)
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
					// 确认是消息记录后才付邻域扫描的代价（每个候选页只做一次）
					if nearTalkers == nil {
						nearTalkers = collectRawTalkers(neighborhood(data, i), nil)
						if nearTalkers == nil {
							nearTalkers = []string{}
						}
					}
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
	// 白名单要包含**历史已知**的会话，不只是本轮扫到的。
	//
	// 踩过：knownSet 原来只由本轮 contacts/groups/sessions 构建，
	// 而合并旧快照发生在更后面。微信内存是流动的，某一轮可能只扫到
	// 部分会话 —— 于是"上一轮已知、这一轮没扫到"的会话里那些消息
	// 全被判成 Unattributed（实测 unattr 稳定在 4 下不去）。
	// 历史已知的会话当然属于本账号，不该因为本轮没扫到就被否掉。
	knownSet := make(map[string]struct{}, len(sessions)+len(contacts)+len(groups)+len(prevSessions)+len(prevContacts))
	for _, s := range sessions {
		knownSet[s.Talker] = struct{}{}
	}
	for _, c := range contacts {
		knownSet[c.UserName] = struct{}{}
	}
	for _, g := range groups {
		knownSet[g.UserName] = struct{}{}
	}
	// 旧快照里的会话一并纳入
	for _, s := range prevSessions {
		if s.Talker != "" {
			knownSet[s.Talker] = struct{}{}
		}
	}
	for _, c := range prevContacts {
		if c.UserName != "" {
			knownSet[c.UserName] = struct{}{}
		}
	}
	for _, g := range prevGroups {
		if g.UserName != "" {
			knownSet[g.UserName] = struct{}{}
		}
	}

	// 阶段二：用 md5 索引回填 talker
	// 只写局部变量 —— 共享字段一律留到阶段 B 发布。
	// 踩过：这里原来直接写 m.debugTalkers/m.debugTables，
	// 与并发的 DebugAttribution() 构成真数据竞争（race 探针实证）。
	talkerIdx := buildTalkerIndex(strPool)
	var tblList []string
	for t := range allTables {
		tblList = append(tblList, t+" -> "+talkerFromTable(t, talkerIdx))
	}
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

		// 回退零：real_sender_id → Name2Id → 发送者。
		//
		// 这条只处理"别人发来的私聊"：发送者即会话。
		// 发送者是自己的情况交给后面的"会话表唯一"规则。
		if msgs[i].Talker == "" {
			if cands, ok := name2idMsg[msgs[i].RealSenderID]; ok && len(cands) == 1 {
				for sender := range cands {
					if sender != m.login.WxID && looksLikeTalker(sender) &&
						!strings.Contains(sender, "@chatroom") {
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
		// 回退一·三：内容里直接写了会话名（最强判据）。
		//
		// 实测：拍一拍等 appmsg 的载荷里带 <chatusername>49401336461@chatroom</chatusername>，
		// 这是消息自报的所属会话，比任何推断都准。
		if msgs[i].Talker == "" {
			if t := chatUsernameFrom(msgs[i].Content); t != "" {
				msgs[i].Talker = t
			}
		}

		// 回退一·四：群消息的内容前缀。
		//
		// 微信群里别人发的消息，正文会以 "<发送者wxid>:\n" 开头
		// （实测："wxid_sample_user0002:\n<msg><emoji ..."）。
		// 这是群消息独有的特征，私聊不会出现。
		// 若会话表里恰好只有一个群，就归给它。
		if msgs[i].Talker == "" && groupPrefixRe.MatchString(msgs[i].Content) {
			var only []string
			for _, ss := range sessions {
				if IsGroupTalker(ss.Talker) {
					only = append(only, ss.Talker)
				}
			}
			if len(only) == 1 {
				msgs[i].Talker = only[0]
			}
		}

		// 回退一·五：会话表里只有一个用户会话时，未归属消息归给它。
		//
		// 依据（实测）：小号会话表只有 wxid_sample_user0001 一个，
		// 消息页邻域里出现的也是"守丶门"而不是"文件传输助手"，
		// 说明自己发出的消息属于那个唯一会话。
		// 多于一个用户会话时不猜（多会话并存时无解）。
		if msgs[i].Talker == "" {
			// 内容带群成员前缀的，不该落到私聊（上面那条已处理，
			// 这里再挡一次：多群并存时宁可留空也不误归）
			if groupPrefixRe.MatchString(msgs[i].Content) {
				continue
			}
			userSess := make([]string, 0, 2)
			for _, ss := range sessions {
				if ss.Talker == "" || IsGroupTalker(ss.Talker) {
					continue
				}
				if _, builtin := builtinTalkers[ss.Talker]; builtin {
					continue
				}
				userSess = append(userSess, ss.Talker)
			}
			if len(userSess) == 1 {
				msgs[i].Talker = userSess[0]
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

	// 阶段二·五：群消息剥离发送者前缀。
	//
	// 必须在归属确定**之后**做：前缀判据依赖 IsGroupTalker(Talker)，
	// 而归因本身要靠内容里的 <chatusername>（含前缀的情况也在内）。
	// 顺序搞反会出现"先剥前缀→归因时认不出消息形态"的连锁失败。
	for i := range msgs {
		if !IsGroupTalker(msgs[i].Talker) {
			continue
		}
		if m := groupPrefixRe.FindStringSubmatch(msgs[i].Content); len(m) > 0 {
			msgs[i].SenderName = strings.TrimSuffix(strings.TrimSuffix(m[0], "\n"), ":")
			msgs[i].Content = msgs[i].Content[len(m[0]):]
		} else if f := fromUsernameFrom(msgs[i].Content); f != "" {
			// appmsg（拍一拍等）没有正文前缀，但载荷里有发送者：
			//   <patinfo><fromusername>wxid_xxx</fromusername>
			// 只从 <patinfo> 里取，避免误把引用原文里的 fromusername 当发送者。
			msgs[i].SenderName = f
		} else {
			continue
		}
		if segs, _, ok := Normalize(msgs[i]); ok {
			msgs[i].Segments = segs
		} else {
			msgs[i].Segments = []Segment{{Kind: "text", Text: msgs[i].Content}}
		}
	}

	// 阶段三：会话白名单过滤。
	//
	// 内存里可能残留**其它账号**的解密页（实测：退出大号登录小号后，
	// 大号页仍在进程内存）。若消息的 talker 不在当前账号的会话集合中，
	// 一律标记 Unattributed，由上层拒绝推送。
	dropCount := 0
	dropNoTalker, dropUnknown := 0, 0
	for i := range msgs {
		if msgs[i].Talker == "" {
			msgs[i].Unattributed = true
			dropCount++
			// 留着但降噪：只提示存在无归属消息，不逐条刷日志。
			// 这类消息通常是内存里残留的其它账号页，静默丢弃会让人
			// 疑惑"为什么消息数对不上"，所以给一条可追溯的痕迹。
			dropNoTalker++
			continue
		}
		_, known := knownSet[msgs[i].Talker]
		if !known {
			_, known = builtinTalkers[msgs[i].Talker]
		}
		if !known {
			msgs[i].Unattributed = true
			dropCount++
			dropUnknown++
			continue
		}
		// 时间下限：早于本账号数据目录创建时间的消息不可能属于本账号。
		//
		// 例外：系统会话（filehelper / weixin / newsapp 等）不随账号迁移。
		// 实测：换号后 filehelper 里的腾讯新闻推送保留了换号前的时间戳，
		// 按时间过滤会把它们全判成"别的账号的"——这是误判。
		// 容差：floorTime 取自数据目录创建时间，与真实"首条消息时间"
		// 之间有秒级偏差（微信先写数据再落目录项、文件系统 mtime 舍入）。
		// 实测：小号 示例用户甲 会话里 4 条消息只比 floorTime 早 11~118 秒，
		// 全被误判成"大号的"——它们其实是本账号自己的历史消息。
		// 真正的跨账号数据差的是几小时甚至几天，130 秒容差足够安全。
		if m.floorTime > 0 && msgs[i].CreateTime < m.floorTime-floorToleranceSec {
			if _, builtin := builtinTalkers[msgs[i].Talker]; !builtin {
				msgs[i].Unattributed = true
				dropCount++
			}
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
	// 用扫描开始的登录快照，不裸读 m.login（共享字段）。
	// 优先级：profile 表里的昵称 > 缓存里的昵称 > 已有的（可能是 wxid）。
	selfNick := loginSnap.Nickname
	if p, ok := profileByName[loginSnap.WxID]; ok && p.NickName != "" {
		selfNick = p.NickName
	} else if nk != nil {
		// 内存页里本账号的 profile 不一定在（自己不在好友表里），
		// 退回持久缓存 —— 上一轮从别处见过的昵称还算数。
		// 踩过：没有这一步，get_login_info 会把 nickname 返回成 wxid。
		if cached := nk.Get(loginSnap.WxID); cached != "" {
			selfNick = cached
		}
	}

	// 阶段三·五：用持久缓存补 nickname。
	//
	// 内存页里的昵称是"有时有时没有"的（进程内存流动），
	// 持久缓存保证同一个 wxid 的昵称一旦见过就不会再丢。
	// 本轮扫描到的新昵称也写回缓存。
	if nk != nil {
		// 1) 本轮扫到的昵称入缓存
		for _, c := range contacts {
			nk.Put(c.UserName, c.NickName)
		}
		for _, g := range groups {
			nk.Put(g.UserName, g.NickName)
		}
		// 本账号昵称也要入缓存：自己不在好友表里，
		// 下一轮扫不到 profile 时就靠这条兜底。
		if selfNick != "" && selfNick != loginSnap.WxID {
			nk.Put(loginSnap.WxID, selfNick)
		}
		// 2) 缓存里有的补回本轮（本轮为空才补，不覆盖新值）
		snap := nk.Snapshot()
		for i := range contacts {
			if contacts[i].NickName == "" {
				contacts[i].NickName = snap[contacts[i].UserName]
			}
		}
		for i := range groups {
			if groups[i].NickName == "" {
				groups[i].NickName = snap[groups[i].UserName]
			}
		}
	}

	m.mu.Lock()
	if selfNick != "" {
		m.login.Nickname = selfNick
	}
	m.skipped = skipped
	if dropNoTalker+dropUnknown > 0 {
		log.Printf("[onebot] 丢弃无归属消息 %d 条（无talker=%d 未知会话=%d），属其它账号残留页",
			dropNoTalker+dropUnknown, dropNoTalker, dropUnknown)
	}
	m.unattributed = dropCount
	m.scans++
	m.lastScan = time.Now()
	if err != nil {
		m.readyErr = err
		m.mu.Unlock()
		return err
	}
	if len(msgs) == 0 && prevScans+1 > 1 {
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
	// 阶段四：发送者昵称回填。
	//
	// 群消息的 SenderName 先填的是 wxid（前缀/patinfo 里只有 wxid），
	// 这里用联系人表换成昵称，下游才能直接显示人名。
	// 找不到就保留 wxid —— 总比空着强。
	nickByWxid := make(map[string]string, len(contacts))
	for _, c := range contacts {
		if c.NickName != "" {
			nickByWxid[c.UserName] = c.NickName
		}
	}
	for i := range msgs {
		if msgs[i].SenderName == "" {
			continue
		}
		if n, ok := nickByWxid[msgs[i].SenderName]; ok {
			msgs[i].SenderName = n
			continue
		}
		// 联系人表里没有（群成员不一定是好友）→ 查持久缓存
		if nk != nil {
			if n := nk.Get(msgs[i].SenderName); n != "" {
				msgs[i].SenderName = n
			}
		}
	}

	// 跨扫描累积合并。
	//
	// 为什么需要：微信进程内存布局是流动的，同一次扫描不一定能命中
	// 所有页。实测运行时 contacts 在 6~22 之间波动，昵称会"时而有时而无"。
	// 单次扫描结果不能直接替换视图，否则下游会看到数据随机丢失。
	//
	// 合并策略（只增不减，且只增可信信息）：
	//   - 联系人：按 wxid 合并，昵称/备注/头像非空才覆盖
	//   - 群：同上
	//   - 会话：按 talker 合并（会话是"存不存在"，不删）
	//   - 消息：按 server_id/local_id 去重合并（历史消息不会消失）
	// 代价是内存单调增长，但消息量级在几千条内可忽略；
	// 真正需要"删"的场景（撤回/退出群）另由业务层判断。
	// 合并用阶段 A 开头的旧快照（prev*），不读 m.* ——
	// 写锁区里读共享字段是数据竞争，再 RLock 就是重入死锁。
	msgs = mergeMessages(prevMsgs, msgs)
	contacts = mergeContacts(prevContacts, contacts)
	groups = mergeContacts(prevGroups, groups)
	sessions = mergeSessions(prevSessions, sessions)

	m.msgs = msgs
	m.contacts = contacts
	m.groups = groups
	m.sessions = sessions
	m.debugTalkers = talkerIdx
	m.debugTables = tblList
	m.mu.Unlock()
	if nk != nil {
		// 落盘失败不影响本轮可用性，但要让人看见
		if err := nk.Save(); err != nil {
			log.Printf("[wechat] 昵称缓存落盘失败: %v", err)
		}
	}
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
	// WCDB_CT_message_content（第 15 列）标记内容编码：
	//   0 = 明文    4 = Zstd 压缩
	// 实测小号上 14 条消息里 12 条是 Zstd —— 不解压就是乱码。
	// 解不开时保留原始字节并标记，绝不把密文当文本推出去。
	if toI64(v[15]) == 4 && IsZstd(mc) {
		if plain, err := ZstdDecompress(mc); err == nil {
			mc = plain
		} else {
			// 跨页截断的记录解不开：这条消息的正文不可用，
			// 但不影响元数据（时间/发送者/类型）的归属判断。
			mc = []byte{}
		}
	}
	// 消息类型列是 64 位，但微信把"appmsg 子类型"打包进高 32 位：
	//   type = 266287972401 = 0x3e00000031 → 高位 62（拍一拍）低位 49（appmsg）
	// 这是微信的刻意设计，不是列错位（实测同页其它记录的低位都正常）。
	// 拆开后用低位做主类型，高位做子类型，与官方 MsgType 语义对齐。
	rawType := toI64(v[2])
	mainType := rawType & 0xFFFFFFFF
	subType := rawType >> 32
	msg := Message{
		LocalID:    rowid,
		SvrID:      toI64(v[1]),
		Type:       MsgType(mainType),
		SubType:    int(subType),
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
// floorToleranceSec 是时间下限的容差窗口（秒）。
//
// 为什么需要：floorTime 是数据目录创建时间，与真实首条消息时间有偏差。
// 实测本账号（小号 测试小号）有 4 条消息只比 floorTime 早 11~118 秒，
// 被误判成"别的账号的"从而永远标 Unattributed —— unattr 卡在 4 降不下来。
// 跨账号数据差的是小时/天级别，130 秒容差不会放过真正的外来数据。
const floorToleranceSec = 130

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
	for i := 0; i < len(data); {
		// 快进到下一个合法起始字符（256 项查表，比四次范围比较快得多）
		if !talkerByte[data[i]] {
			i++
			continue
		}
		j := i + 1
		limit := i + maxLen
		if limit > len(data) {
			limit = len(data)
		}
		for j < limit && talkerByte[data[j]] {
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

// talkerByte 标记哪些字节属于 talker 字符集 [A-Za-z0-9_@.-]。
// 实测所有 talker 只由这些字符组成；用查表把内层判断压到一次数组访问。
var talkerByte = func() (t [256]bool) {
	for c := 'a'; c <= 'z'; c++ {
		t[c] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[c] = true
	}
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	for _, c := range []byte{'_', '@', '.', '-'} {
		t[c] = true
	}
	return
}()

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
	// 群成员表（ChatRoom 的 member 列表）不一定在内存页里，
	// 但消息正文的发送者前缀提供了可靠证据：
	//   "wxid_xxx:\n..." 和拍一拍的 <patinfo><fromusername>
	// 这些都是真实发过言的成员。
	//
	// 返回的是"见过的成员"，不是完整成员名单 —— 必须在调用方
	// 文档里说清这个边界（见 docs/15 限制清单）。
	// SenderName 里可能是 wxid（还没换成昵称），也可能是昵称。
	// 反查时两种都给一次，用 wxid 形态做 key，昵称做显示名。
	nick2id := make(map[string]string, len(m.contacts))
	id2nick := make(map[string]string, len(m.contacts))
	for _, c := range m.contacts {
		if c.NickName != "" {
			nick2id[c.NickName] = c.UserName
			id2nick[c.UserName] = c.NickName
		}
	}
	seen := map[string]string{} // wxid -> 昵称
	for _, msg := range m.msgs {
		if msg.Talker != g || msg.SenderName == "" {
			continue
		}
		if id, ok := nick2id[msg.SenderName]; ok {
			seen[id] = msg.SenderName
			continue
		}
		// 已经是 wxid 形态
		seen[msg.SenderName] = id2nick[msg.SenderName]
	}
	if len(seen) == 0 {
		// 一条消息都没见过 → 真空，返回空列表而不是错误。
		// 之前返 1403 是错的：账号已登录，只是没有可用证据。
		return []Contact{}, nil
	}
	out := make([]Contact, 0, len(seen))
	for id, n := range seen {
		out = append(out, Contact{UserName: id, NickName: n})
	}
	return out, nil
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
	// ready_err 必须出现在统计里：只看 messages=0 分不清
	// "没登录"、"进程没了"、"缺 SYS_PTRACE"、"内存里没有消息页"。
	out := map[string]interface{}{
		"scans":          m.scans,
		"messages":       len(m.msgs),
		"contacts":       len(m.contacts),
		"groups":         len(m.groups),
		"sessions":       len(m.sessions),
		"skipped_bytes":  m.skipped,
		"unattributed":   m.unattributed,
		"floor_time":     m.floorTime,
		"last_scan_unix": m.lastScan.Unix(),
		"ready_ok":       m.readyErr == nil,
	}
	if m.readyErr != nil {
		out["ready_err"] = m.readyErr.Error()
	}
	return out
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
				// 微信重启后 PID 会变，旧 PID 的 /proc 消失 → 扫描永远失败。
				// 这里做 PID 自愈：进程没了就重新探测，探到就切过去。
				if !m.processAlive() {
					old := m.PID()
					if np := FindWeChatPID(); np > 0 && np != old {
						m.retarget(np)
						log.Printf("[onebot] 微信进程已重启：pid %d → %d，已切换数据源",
							old, np)
					}
				}
				// 扫描失败不致命：微信可能正在 GC 或进程刚重启。
				// 只记录错误，保持上一份快照可用（readyErr 由 Scan 内部维护）。
				_ = m.Scan()
			}
		}
	}()
}

// processAlive 报告目标进程是否还在。
func (m *MemPageSource) processAlive() bool {
	m.mu.RLock()
	pid := m.pid
	m.mu.RUnlock()
	if pid <= 0 {
		return false
	}
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

// setReadyErr 记录最近一次扫描失败原因，供 Ready()/health 展示。
//
// 存在的意义：没有它，/health 只能说"没准备好"，说不出**为什么**。
// 运维需要区分：没登录 / 进程没了 / 缺 SYS_PTRACE / 内存里没有消息页。
func (m *MemPageSource) setReadyErr(err error) {
	m.mu.Lock()
	m.readyErr = err
	m.mu.Unlock()
}

// Epoch 返回数据源世代号（换进程时自增）。
func (m *MemPageSource) Epoch() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.epoch
}

// retarget 切换数据源到新的微信进程，并清空旧快照。
//
// 换进程意味着内存内容整体换了一份：旧消息、旧会话都不能沿用，
// 否则会把两个进程的快照混在一起（实测过：换号后旧账号数据残留）。
func (m *MemPageSource) retarget(pid int) {
	old := m.PID()
	m.mu.Lock()
	m.pid = pid
	// 旧快照全部作废
	m.msgs = nil
	m.contacts = nil
	m.groups = nil
	m.sessions = nil
	m.debugTables = nil
	m.debugTalkers = nil
	m.readyErr = nil
	m.unattributed = 0
	m.skipped = 0
	m.scans = 0
	// 世代号自增：告诉消费者"旧游标作废"。
	//
	// 为什么必须有：游标比的是 local_id，而换进程后新进程的
	// local_id 从头开始，比旧游标小 → ReadNew 的 `LocalID > c.LocalID`
	// 永远不成立 → **新消息永久丢失**，且 /health 显示一切正常。
	m.epoch++
	m.mu.Unlock()
	log.Printf("[onebot] 数据源重定向: pid %d → %d（旧快照已清空，epoch=%d）", old, pid, m.Epoch())
}

var _ = log.Printf

// groupPrefixRe 匹配群消息正文前的 "<wxid>:\n" 发送者前缀。
var groupPrefixRe = regexp.MustCompile(`^wxid_[A-Za-z0-9_]+:\n`)

// patInfoFromRe 提取拍一拍载荷里的发送者。
var patInfoFromRe = regexp.MustCompile(`<patinfo><fromusername>([^<]{4,128})</fromusername>`)

// fromUsernameFrom 从拍一拍载荷取发送者 wxid。
func fromUsernameFrom(content string) string {
	m := patInfoFromRe.FindStringSubmatch(content)
	if len(m) < 2 {
		return ""
	}
	if looksLikeTalker(m[1]) {
		return m[1]
	}
	return ""
}

// chatUsernameRe 提取 appmsg 载荷里自报的会话名。
var chatUsernameRe = regexp.MustCompile(`<chatusername>([^<]{4,128})</chatusername>`)

// chatUsernameFrom 从消息内容里取出 <chatusername> 的值。
// 只在值确实像会话名（wxid_/gh_/@chatroom）时返回，避免把空标签当真。
func chatUsernameFrom(content string) string {
	m := chatUsernameRe.FindStringSubmatch(content)
	if len(m) < 2 {
		return ""
	}
	v := m[1]
	if looksLikeTalker(v) {
		return v
	}
	return ""
}

// collectStrings 一次遍历同时收集 talker 候选与 Msg_<32hex> 表名。
//
// 为什么合并：两者原本各扫一遍全内存（合计 2.3s / 4.2s，占扫描一半以上）。
// talker 字符集已包含 Msg_ 的全部字符，所以同一段扫描结果
// 既可以是 talker 候选，也可以是表名前缀 —— 没必要走两遍。
func collectStringsAndTables(data []byte, talkers, tables map[string]struct{}) {
	const minLen, maxLen = 4, 128
	const tableLen = 4 + 32 // "Msg_" + 32 hex
	for i := 0; i < len(data); {
		if !talkerByte[data[i]] {
			i++
			continue
		}
		j := i + 1
		limit := i + maxLen
		if limit > len(data) {
			limit = len(data)
		}
		for j < limit && talkerByte[data[j]] {
			j++
		}
		run := data[i:j]
		if len(run) >= minLen {
			// 先做形态过滤再插入 map：
			// 原始内存里绝大多数 ASCII 串是代码符号/路径/日志，
			// 全塞进 map 会让 hash 与扩容吃掉一半扫描时间。
			// 判据与 looksLikeTalker 一致，但作用在 []byte 上避免转 string。
			if talkers != nil && byteLooksLikeTalker(run) {
				talkers[string(run)] = struct{}{}
			}
			// 同一段里可能是 "Msg_"+32hex（表名会紧跟在别的字符后，
			// 所以要对每个可能的起点单独判断，不能只看 run 头部）
			if tables != nil {
				for k := 0; k+tableLen <= len(run); k++ {
					if run[k] != 'M' || run[k+1] != 's' || run[k+2] != 'g' || run[k+3] != '_' {
						continue
					}
					seg := run[k+4 : k+tableLen]
					ok := true
					for _, c := range seg {
						if !hexLower[c] {
							ok = false
							break
						}
					}
					if ok {
						tables[string(run[k:k+tableLen])] = struct{}{}
					}
				}
			}
		}
		i = j
	}
}

// byteLooksLikeTalker 是 looksLikeTalker 的 []byte 版本（免分配）。
func byteLooksLikeTalker(b []byte) bool {
	if len(b) < 4 || len(b) > 128 {
		return false
	}
	if bytes.HasPrefix(b, []byte("wxid_")) ||
		bytes.HasPrefix(b, []byte("gh_")) ||
		bytes.Contains(b, []byte("@chatroom")) {
		return true
	}
	// 系统内置会话名：只在短串里比对，避免长串误判
	if len(b) <= 16 {
		switch string(b) {
		case "filehelper", "weixin", "newsapp", "qqmail", "fmessage",
			"medianote", "floatbottle", "notifymessage", "voipnotifymessage",
			"qqsafe", "weibo", "voicevoipapp", "voiceinputapp",
			"linkedinplugin", "exmail_tool", "qqfriend", "mphelper":
			return true
		}
	}
	return false
}

// collectMsgTables 从原始内存里收集所有 Msg_<32 hex> 表名。
// collectMsgTables 从原始内存里收集所有 Msg_<32 hex> 表名。
//
// 表名会出现在非 b-tree 结构里（sqlite_master 缓存、页缓存等），
// 所以要和 talker 一样在原始字节里找。
// 优化：Msg_ 前缀本身是合法 talker 字符，复用同一次扫描的结果。
func collectMsgTables(data []byte, out map[string]struct{}) {
	const prefix = "Msg_"
	const want = len(prefix) + 32
	if len(data) < want {
		return
	}
	for i := 0; i+want <= len(data); i++ {
		if data[i] != 'M' {
			continue
		}
		if data[i+1] != 's' || data[i+2] != 'g' || data[i+3] != '_' {
			continue
		}
		h := data[i+4 : i+want]
		ok := true
		for _, c := range h {
			if !hexLower[c] {
				ok = false
				break
			}
		}
		if ok {
			out[string(data[i:i+want])] = struct{}{}
		}
	}
}

// hexLower 标记小写十六进制字符（查表代替范围比较）。
var hexLower = func() (t [256]bool) {
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	for c := 'a'; c <= 'f'; c++ {
		t[c] = true
	}
	return
}()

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

// AllTalkers 返回当前快照里出现过的全部会话名（诊断/反查用）。
func (m *MemPageSource) AllTalkers() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := map[string]struct{}{}
	for _, s := range m.sessions {
		if s.Talker != "" {
			seen[s.Talker] = struct{}{}
		}
	}
	for _, c := range m.contacts {
		if c.UserName != "" {
			seen[c.UserName] = struct{}{}
		}
	}
	for _, g := range m.groups {
		if g.UserName != "" {
			seen[g.UserName] = struct{}{}
		}
	}
	// 消息里出现过的 talker 也必须算。
	//
	// 踩过：原来只从 sessions/contacts/groups 收集，于是像 filehelper
	// 这种**不在会话列表里**的系统会话永远反查不到 chat_id →
	// wechat_get_chat_history(filehelper) 恒返回 0 条，
	// 而 get_friend_msg_history 却能查到 —— 同一个会话两套结果。
	// 消息自己就是最权威的 talker 来源，不该被漏掉。
	for _, m2 := range m.msgs {
		if m2.Talker != "" {
			seen[m2.Talker] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	return out
}

func DebugUnattributed(pid int) []string {
	src := NewMemPageSource(pid)
	if err := src.Scan(); err != nil {
		return []string{"scan: " + err.Error()}
	}
	src.mu.RLock()
	defer src.mu.RUnlock()
	var out []string
	for _, m := range src.msgs {
		if !m.Unattributed {
			continue
		}
		c := m.Content
		if len(c) > 60 {
			c = c[:60]
		}
		out = append(out, fmt.Sprintf("svr=%-20d type=%-4d sub=%-3d ct=%d talker=%q content=%q",
			m.SvrID, m.Type, m.SubType, m.CreateTime, m.Talker, c))
	}
	return out
}

func DebugUnattr(pid int, wxid string, floor int64) []string {
	src := NewMemPageSource(pid)
	if wxid != "" {
		src.SetLogin(wxid, "")
	}
	if floor > 0 {
		src.SetFloorTime(floor)
	}
	if err := src.Scan(); err != nil {
		return []string{"scan: " + err.Error()}
	}
	src.mu.RLock()
	defer src.mu.RUnlock()
	var out []string
	for _, m := range src.msgs {
		if !m.Unattributed {
			continue
		}
		c := m.Content
		if len(c) > 50 {
			c = c[:50]
		}
		out = append(out, fmt.Sprintf("svr=%-20d type=%-3d sub=%-3d ct=%-11d talker=%-22q %q",
			m.SvrID, m.Type, m.SubType, m.CreateTime, m.Talker, c))
	}
	return out
}

// mergeMessages 合并两次扫描的消息（按 server_id 优先、local_id 兜底）。
// 新结果的字段优先，但空内容不覆盖已有内容。
func mergeMessages(old, cur []Message) []Message {
	key := func(m Message) int64 {
		if m.SvrID != 0 {
			return m.SvrID
		}
		return -m.LocalID
	}
	idx := make(map[int64]int, len(old)+len(cur))
	out := make([]Message, 0, len(old)+len(cur))
	for _, m := range old {
		idx[key(m)] = len(out)
		out = append(out, m)
	}
	for _, m := range cur {
		k := key(m)
		if i, ok := idx[k]; ok {
			// 已有的保留，只用新结果补空字段
			if out[i].Content == "" && m.Content != "" {
				out[i].Content = m.Content
				out[i].Segments = m.Segments
			}
			if out[i].Talker == "" && m.Talker != "" {
				out[i].Talker = m.Talker
			}
			if out[i].SenderName == "" && m.SenderName != "" {
				out[i].SenderName = m.SenderName
			}
			out[i].Unattributed = out[i].Unattributed && m.Unattributed
			continue
		}
		idx[k] = len(out)
		out = append(out, m)
	}
	return out
}

// mergeContacts 合并联系人或群（按 UserName），非空字段才覆盖。
func mergeContacts(old, cur []Contact) []Contact {
	idx := make(map[string]int, len(old)+len(cur))
	out := make([]Contact, 0, len(old)+len(cur))
	for _, c := range old {
		idx[c.UserName] = len(out)
		out = append(out, c)
	}
	for _, c := range cur {
		if i, ok := idx[c.UserName]; ok {
			if c.NickName != "" {
				out[i].NickName = c.NickName
			}
			if c.Remark != "" {
				out[i].Remark = c.Remark
			}
			if c.Avatar != "" {
				out[i].Avatar = c.Avatar
			}
			continue
		}
		idx[c.UserName] = len(out)
		out = append(out, c)
	}
	return out
}

// mergeSessions 合并会话（按 talker）。会话只增不减。
func mergeSessions(old, cur []Session) []Session {
	idx := make(map[string]int, len(old)+len(cur))
	out := make([]Session, 0, len(old)+len(cur))
	for _, s := range old {
		idx[s.Talker] = len(out)
		out = append(out, s)
	}
	for _, s := range cur {
		if i, ok := idx[s.Talker]; ok {
			if s.Unread > out[i].Unread {
				out[i].Unread = s.Unread
			}
			continue
		}
		idx[s.Talker] = len(out)
		out = append(out, s)
	}
	return out
}
