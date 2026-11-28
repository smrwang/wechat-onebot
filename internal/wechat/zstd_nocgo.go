//go:build !cgo

package wechat

import "errors"

// IsZstd 在无 cgo 构建里仍然可用（只判断魔数）。
func IsZstd(b []byte) bool {
	return len(b) >= 4 && b[0] == 0x28 && b[1] == 0xb5 && b[2] == 0x2f && b[3] == 0xfd
}

// ZstdDecompress 在无 cgo 构建里不可用。
//
// 容器镜像刻意保留 cgo + libzstd，否则群消息、拍一拍、卡片消息都会变成乱码。
// 这个分支只用于 `CGO_ENABLED=0` 的交叉编译冒烟测试。
func ZstdDecompress(src []byte) ([]byte, error) {
	return nil, errors.New("zstd: 本构建未启用 cgo，无法解压 Zstd 载荷")
}
