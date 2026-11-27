package wechat

// 从微信数据目录推断当前登录账号。
//
// 依据：~/文档/xwechat_files/<wxid>_<hash>/ 是当前登录账号的数据根，
// 且 <wxid>/key_info.dat 的 mtime 与登录时刻相关。
// 这里用「最近被写入的数据目录」作为登录账号判定，不做任何猜测性推导。

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type loginDir struct {
	WxID string
	Path string
	Mod  time.Time
}

// DetectLoginInfo 返回登录 wxid 与该账号数据目录的最早可信时间（秒）。
//
// floor 取 db_storage 目录里最早的文件创建时间：微信不会把旧账号的消息
// 写进新账号的库，所以早于 floor 的消息必然属于别的账号。
func DetectLoginInfo(filesRoot string) (wxid string, floor int64, ok bool) {
	wxid, dir, ok := detectLoginDir(filesRoot)
	if !ok {
		return "", 0, false
	}
	return wxid, dirFloorTime(dir), true
}

// dirFloorTime 取目录内所有 .db 文件的最早 mtime（秒）。
func dirFloorTime(dir string) int64 {
	root := filepath.Join(dir, "db_storage")
	var best int64
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(p, ".db") {
			return nil
		}
		t := info.ModTime().Unix()
		if best == 0 || t < best {
			best = t
		}
		return nil
	})
	return best
}

// DetectLogin 从 xwechat_files 目录推断当前登录的 wxid。
func DetectLogin(filesRoot string) (wxid string, ok bool) {
	w, _, ok := detectLoginDir(filesRoot)
	return w, ok
}

func detectLoginDir(filesRoot string) (wxid, dir string, ok bool) {
	ents, err := os.ReadDir(filesRoot)
	if err != nil {
		return "", "", false
	}
	var dirs []loginDir
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		// 形如 wxid_xxxxxxxxxxxx_abcd 或 自定义微信号_hash
		idx := strings.LastIndex(name, "_")
		if idx <= 0 || idx == len(name)-1 {
			continue
		}
		// 后缀必须是 4 位 hex
		suf := name[idx+1:]
		if len(suf) != 4 || !isHex(suf) {
			continue
		}
		base := name[:idx]
		if base == "all_users" || base == "WMPF" {
			continue
		}
		p := filepath.Join(filesRoot, name)
		info, err := e.Info()
		if err != nil {
			continue
		}
		// 优先用 db_storage 的 mtime
		mt := info.ModTime()
		if di, err := os.Stat(filepath.Join(p, "db_storage")); err == nil {
			mt = di.ModTime()
		}
		dirs = append(dirs, loginDir{WxID: base, Path: p, Mod: mt})
	}
	if len(dirs) == 0 {
		return "", "", false
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Mod.After(dirs[j].Mod) })
	return dirs[0].WxID, dirs[0].Path, true
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
