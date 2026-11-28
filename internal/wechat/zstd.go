//go:build cgo

package wechat

/*
// 零外部 Go 依赖：直接绑定系统自带的 libzstd。
//
// 为什么不用第三方 Go 库：
//   1) 项目原则是只用标准库（本文件是唯一的 cgo 例外，且只依赖系统库）
//   2) 微信 Linux 客户端用 Zstd 压缩 message_content，必须能解
//   3) 拉不到外部模块（离线环境），系统 libzstd.so.1 一定有
//
// 版本注意：只用稳定 ABI 的四个函数（decompress / isError / getErrorName /
// ZSTD_getFrameContentSize），跨版本安全。
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

// 手写声明，省掉 libzstd-dev 头文件依赖
extern size_t ZSTD_decompress(void *dst, size_t dstCap, const void *src, size_t srcSize);
extern unsigned ZSTD_isError(size_t code);
extern const char *ZSTD_getErrorName(size_t code);
extern unsigned long long ZSTD_getFrameContentSize(const void *src, size_t srcSize);

// 链接系统库：libzstd.so.1 在 Debian/Ubuntu 上是 libzstd 的运行时目标
#pragma comment(lib, "zstd")
*/
// #cgo LDFLAGS: -l:libzstd.so.1
import "C"

import (
	"errors"
	"unsafe"
)

// ZstdMagic 是 Zstd 帧魔数（0x28B52FFD 小端）。
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// IsZstd 判断载荷是否是 Zstd 帧。
func IsZstd(b []byte) bool {
	return len(b) >= 4 && b[0] == zstdMagic[0] && b[1] == zstdMagic[1] &&
		b[2] == zstdMagic[2] && b[3] == zstdMagic[3]
}

// ZstdDecompress 解压一个完整的 Zstd 帧。
//
// 优先用帧头里声明的原始大小分配缓冲区；如果帧头没写大小（流式帧），
// 退化为逐步放大重试。实测微信写的是带大小信息的帧，第一条路就走通。
func ZstdDecompress(src []byte) ([]byte, error) {
	if len(src) < 8 || !IsZstd(src) {
		return nil, errors.New("zstd: 不是 Zstd 帧")
	}
	// 帧头声明的内容大小；ZSTD_CONTENTSIZE_UNKNOWN/FIELD 是 (1<<64)-1 ~ -2
	var capHint uint64
	if cs := uint64(C.ZSTD_getFrameContentSize(
		unsafe.Pointer(&src[0]), C.size_t(len(src)))); cs < 1<<40 {
		capHint = cs
	}
	if capHint == 0 {
		capHint = uint64(len(src)) * 8
		if capHint < 4096 {
			capHint = 4096
		}
		if capHint > 64<<20 {
			capHint = 64 << 20
		}
	}

	for attempt := 0; attempt < 5; attempt++ {
		dst := make([]byte, capHint)
		rc := C.ZSTD_decompress(
			unsafe.Pointer(&dst[0]), C.size_t(len(dst)),
			unsafe.Pointer(&src[0]), C.size_t(len(src)))
		if C.ZSTD_isError(rc) == 0 {
			return dst[:int(rc)], nil
		}
		name := C.GoString(C.ZSTD_getErrorName(rc))
		// 目标缓冲区太小 → 放大重试；其它错误直接返回
		if name != "Destination buffer is too small" {
			return nil, errors.New("zstd: " + name)
		}
		capHint *= 2
		if capHint > 256<<20 {
			return nil, errors.New("zstd: 解压后超过 256MB，疑似数据损坏")
		}
	}
	return nil, errors.New("zstd: 重试 5 次仍不够大")
}
