/* 观察器 v5：拦 gquic_send —— 找到真正的明文入口。
 *
 * 排查历程（每一层都被实测否掉）：
 *   v1 writev        → strace 证明网络 I/O 走 sendmsg，writev 零调用
 *   v2 SendMMMojoWriteInfo → 捕获到的是 wxplayer 的 IPC，主进程零调用
 *   v3 writev+sendmsg → 拿到的是 mmtls 密文（加密在用户态完成）
 *   v4 MMMojo 全链路  → 主进程仍零调用
 *
 * 真正的入口：libandromeda.so 的 gquic_send。
 *   证据：nm -D --undefined-only wechat → U gquic_send
 *         nm -D --defined-only libandromeda.so → T gquic_send (148 个导出一员)
 *         objdump 反汇编 → gquic_send(int fd, const void *buf, size_t len)
 *         寄存器：edi=fd, rsi=buf, rdx=len
 *   与 send(2) 同构。QUIC 层入口，数据在此仍是**明文**，
 *   加密发生在 andromeda 内部的 TLS 1.3 层。
 *
 * 安全边界：
 *   · 完全透传：不改参数、不改返回值、不吞异常
 *   · 记录失败绝不影响发送（所有写日志操作包在 enabled 判断里）
 *   · 只落前 48 字节 hex —— 足够识别协议头，不足以泄露长文本
 *   · 明文正文默认不落盘，需要时用 WXOB_SENDHOOK_BODY=1 显式开启
 */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

static int out_fd = -1;
static int inited = 0;
static int enabled = -1;
static int want_body = 0;
static unsigned long seq = 0;

static void init_once(void) {
    if (inited) return;
    inited = 1;
    const char *e = getenv("WXOB_SENDHOOK");
    enabled = (e && e[0] == '1') ? 1 : 0;
    if (!enabled) return;
    const char *wb = getenv("WXOB_SENDHOOK_BODY");
    want_body = (wb && wb[0] == '1') ? 1 : 0;
    const char *p = getenv("WXOB_SENDHOOK_OUT");
    if (!p) p = "/tmp/wxsendhook/calls.log";
    char dir[512];
    snprintf(dir, sizeof dir, "%s", p);
    char *sl = strrchr(dir, '/');
    if (sl) { *sl = 0; mkdir(dir, 0700); }
    out_fd = open(p, O_WRONLY | O_CREAT | O_APPEND, 0600);
}

static void emit(const char *s) {
    if (out_fd >= 0) (void)!write(out_fd, s, strlen(s));
}

static void hexhead(char *dst, size_t dstsz, const unsigned char *src, size_t n, size_t maxb) {
    size_t k = n < maxb ? n : maxb, o = 0;
    for (size_t i = 0; i < k && o + 3 < dstsz; i++)
        o += (size_t)snprintf(dst + o, dstsz - o, "%02x", src[i]);
    dst[o] = 0;
}

__attribute__((constructor))
static void on_load(void) {
    init_once();
    char b[128];
    snprintf(b, sizeof b, "[load] pid=%d v5\n", (int)getpid());
    if (enabled) emit(b);
    const char *m = getenv("WXPROBE_MARK");
    if (!m) m = "/tmp/wxprobe_loaded.txt";
    int f = open(m, O_WRONLY | O_CREAT | O_APPEND, 0600);
    if (f >= 0) {
        char mb[80];
        int n = snprintf(mb, sizeof mb, "pid=%d v5\n", (int)getpid());
        if (n > 0) (void)!write(f, mb, (size_t)n);
        close(f);
    }
}

typedef long (*gquic_send_fn)(int, const void *, size_t);

__attribute__((visibility("default")))
long gquic_send(int fd, const void *buf, size_t len) {
    init_once();
    static gquic_send_fn real = NULL;
    if (!real) {
        real = (gquic_send_fn)dlsym(RTLD_NEXT, "gquic_send");
        if (!real) {
            void *h = dlopen("/opt/wechat/libandromeda.so", RTLD_NOW | RTLD_NOLOAD);
            if (h) real = (gquic_send_fn)dlsym(h, "gquic_send");
        }
    }

    if (enabled && buf && len > 0) {
        unsigned long n = __sync_fetch_and_add(&seq, 1);
        char hx[160];
        hexhead(hx, sizeof hx, (const unsigned char *)buf, len, 48);
        char lb[288];
        snprintf(lb, sizeof lb, "[gq] seq=%lu pid=%d fd=%d len=%zu head48=%s\n",
                 n, (int)getpid(), fd, len, hx);
        emit(lb);

        /* 正文按需落盘：默认关闭，避免聊天内容进日志 */
        if (want_body && len >= 8 && len < 65536) {
            char pbuf[512];
            snprintf(pbuf, sizeof pbuf, "/tmp/wxsendhook/body-%lu.bin", n);
            int bf = open(pbuf, O_WRONLY | O_CREAT | O_TRUNC, 0600);
            if (bf >= 0) { (void)!write(bf, buf, len); close(bf); }
        }
    }
    return real ? real(fd, buf, len) : -1;
}
