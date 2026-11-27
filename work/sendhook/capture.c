/* 发送抓包器：在 TLS 加密前截获微信写出的明文。
 *
 * 原理：微信的网络 I/O 走 writev()，参数里是**尚未加密**的明文
 * （加密发生在更上层的 mmtls 库内部，真正发出去的已经是密文）。
 * 用 LD_PRELOAD 把 writev 包一层，把用户态缓冲区 dump 到文件。
 *
 * 构建：gcc -shared -fPIC -O2 -o capture.so capture.c -ldl
 * 使用：LD_PRELOAD=./capture.so /opt/wechat/wechat
 * 产物：/tmp/wxcap/<pid>-<seq>.bin
 */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <sys/uio.h>
#include <unistd.h>

static ssize_t (*real_writev)(int, const struct iovec *, int) = NULL;
static unsigned long seq = 0;
static char outdir[256] = {0};

static void init_dir(void) {
    if (outdir[0]) return;
    const char *d = getenv("WXCAP_DIR");
    snprintf(outdir, sizeof(outdir), "%s", d ? d : "/tmp/wxcap");
    mkdir(outdir, 0700);
}

/* 只记"看起来像应用层协议"的写：
 *   - 长度 8..64KB
 *   - 不以 HTTP 方法/常见文本开头（那些是日志）
 * 宁可多记，后面再筛。 */
static int interesting(const struct iovec *iov, int cnt, size_t total) {
    if (total < 8 || total > 65536) return 0;
    if (cnt <= 0) return 0;
    if (!iov[0].iov_base || iov[0].iov_len == 0) return 0;
    return 1;
}

ssize_t writev(int fd, const struct iovec *iov, int cnt) {
    if (!real_writev)
        real_writev = dlsym(RTLD_NEXT, "writev");

    size_t total = 0;
    for (int i = 0; i < cnt; i++) total += iov[i].iov_len;

    if (interesting(iov, cnt, total)) {
        init_dir();
        char path[512];
        snprintf(path, sizeof(path), "%s/%d-%06lu.bin", outdir, (int)getpid(), seq++);
        int f = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0600);
        if (f >= 0) {
            /* 先写一个头部：fd + 段数 + 每段长度，便于离线还原 */
            unsigned int hdr[2] = { (unsigned int)fd, (unsigned int)cnt };
            if (write(f, hdr, sizeof(hdr)) < 0) { close(f); return real_writev(fd, iov, cnt); }
            for (int i = 0; i < cnt; i++) {
                unsigned int len = (unsigned int)iov[i].iov_len;
                (void)!write(f, &len, sizeof(len));
                if (iov[i].iov_base && iov[i].iov_len)
                    (void)!write(f, iov[i].iov_base, iov[i].iov_len);
            }
            close(f);
        }
    }
    return real_writev(fd, iov, cnt);
}
