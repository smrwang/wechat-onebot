// hook/wxprobe.c —— A1 只读观察探针（**不是功能 Hook**）
//
// 目的：在 recv/recvfrom 边界记录「缓冲区指针 / TID / 时间戳 / 返回长度 / 调用栈」，
//       以便外部进程按地址轮询该缓冲区，观察密文何时被就地解密。
//
// 边界（严格遵守）：
//   * 100% pass-through：不修改缓冲区、不改变返回值、不拦截、不阻断
//   * 不解析内容、不记录完整 payload（只记录前 32 字节指纹，用于外部匹配）
//   * 输出 0600 文件，路径由 WXPROBE_OUT 指定（默认 /tmp/wxprobe.log）
//   * 只在帧头匹配 17 F1 04 01 时记录（减少噪声）
//
// 编译：gcc -shared -fPIC -O2 -o wxprobe.so hook/wxprobe.c -ldl
// 运行：LD_PRELOAD=/abs/wxprobe.so ./wechat

#define _GNU_SOURCE
#include <dlfcn.h>
#include <execinfo.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/syscall.h>
#include <sys/types.h>
#include <time.h>
#include <unistd.h>

static int g_fd = -1;
static int g_on = 0;
static int g_n = 0;
static int g_max = 200;

/* 采样线程：recv 返回后以 200us 粒度盯住同一缓冲区，
 * 记录内容变化（用于捕获"就地解密后的明文"）。
 * 纯只读：只 pread 自己的内存，不写目标缓冲区。 */
static volatile int g_cand_fd = -1;
static volatile unsigned long g_cand_obj = 0;
static volatile int g_cand_seq = 0;
static unsigned long g_last_obj = 0;

/* 调用方的 r15（callee-saved，在 recv 入口仍持有调用者的值）。
 * 依据：主程序 0x7966730 处 `mov 0x8c8(%r15),%rdi` → 网络对象；
 *       0x796673c `mov (%rdi),%rax` → vtable；0x796673f `call *0x20(%rax)` → 收包回调。
 * 这里只读寄存器与指针，不修改任何状态。 */
static unsigned long g_last_r15 = 0;
static unsigned long g_last_handler = 0;

static ssize_t (*real_recv)(int, void *, size_t, int);
static ssize_t (*real_recvfrom)(int, void *, size_t, int, void *, socklen_t *);


static void probe_init(void)
{
    if (g_on)
        return;
    const char *p = getenv("WXPROBE_OUT");
    if (!p || !*p)
        p = "/tmp/wxprobe.log";
    g_fd = open(p, O_WRONLY | O_CREAT | O_APPEND | O_CLOEXEC, 0600);
    const char *m = getenv("WXPROBE_MAX");
    if (m && *m)
        g_max = atoi(m);
    real_recv = dlsym(RTLD_NEXT, "recv");
    real_recvfrom = dlsym(RTLD_NEXT, "recvfrom");
    g_on = 1;
}

static void emit(int fd, const void *buf, ssize_t ret, const char *via)
{
    if (g_fd < 0 || ret <= 0 || ret < 100)
        return;
    const unsigned char *b = (const unsigned char *)buf;
    /* 只认业务帧：17 F1 04 01 */
    if (!(b[0] == 0x17 && b[1] == 0xf1 && b[2] == 0x04 && b[3] == 0x01))
        return;

    void *bt[12];
    int nbt = backtrace(bt, 12);
    char line[1024];
    int off = snprintf(line, sizeof(line), "%ld %d %lld %d %zd %p %s ",
                       (long)syscall(SYS_gettid), fd,
                       (long long)time(NULL) * 1000,
                       (int)ret, ret, buf, via);
    for (int i = 0; i < 24 && i < ret && off < (int)sizeof(line) - 4; i++)
        off += snprintf(line + off, sizeof(line) - off, "%02x", b[i]);
    off += snprintf(line + off, sizeof(line) - off, " |");
    for (int i = 0; i < nbt && off < (int)sizeof(line) - 20; i++)
        off += snprintf(line + off, sizeof(line) - off, " %p", bt[i]);
    off += snprintf(line + off, sizeof(line) - off, "\n");
    ssize_t w = write(g_fd, line, (size_t)off);
    (void)w;

    /* 只保存候选（fd + obj + 调用栈），不在 recv 路径上做任何重活。
     * 依据：探针里做 memcpy 采样/多次解引用会显著拖慢 1s 轮询（实测 18 帧 → 1 帧）。 */
    g_cand_fd = fd;
    g_cand_obj = 0;
    if (g_last_r15) {
        unsigned long o = *(volatile unsigned long *)(g_last_r15 + 0x8c8);
        if (o > 0x10000 && o < 0x7fffffffffffUL)
            g_cand_obj = o;
    }
    g_cand_seq++;

    /* 每帧解析一次分发链（6 次解引用，成本可忽略；昂贵的是之前被移除的 memcpy 采样） */
    if (g_cand_obj && g_cand_obj != g_last_obj) {
        g_last_obj = g_cand_obj;
        unsigned long vt = *(volatile unsigned long *)g_cand_obj;
        unsigned long h = 0, inner = 0, vt2 = 0, real = 0;
        if (vt > 0x10000 && vt < 0x7fffffffffffUL)
            h = *(volatile unsigned long *)(vt + 0x20);
        if (g_cand_obj) {
            inner = *(volatile unsigned long *)(g_cand_obj + 0x78);
            if (inner > 0x10000 && inner < 0x7fffffffffffUL) {
                vt2 = *(volatile unsigned long *)inner;
                if (vt2 > 0x10000 && vt2 < 0x7fffffffffffUL)
                    real = *(volatile unsigned long *)(vt2 + 0x28);
            }
        }
        unsigned long gate = 0;
        if (g_last_r15)
            gate = *(volatile unsigned long *)(g_last_r15 + 0x608);
        char l2[240];
        int o2 = snprintf(l2, sizeof(l2),
                          "FDCHAIN fd=%d gate608=%lx obj=%lx handler=%lx real=%lx\n",
                          fd, gate, g_cand_obj, h, real);
        ssize_t w2 = write(g_fd, l2, (size_t)o2);
        (void)w2;
    }

    if (++g_n >= g_max)
        g_on = 2; /* 停止记录，但仍 pass-through */
}

ssize_t recv(int fd, void *buf, size_t len, int flags)
{
    unsigned long r15v = 0;
    __asm__ volatile("movq %%r15, %0" : "=r"(r15v));
    g_last_r15 = r15v;
    if (!g_on)
        probe_init();
    ssize_t r = real_recv(fd, buf, len, flags);
    if (g_on == 1) {
        emit(fd, buf, r, "recv");
    }
    return r;
}

ssize_t recvfrom(int fd, void *buf, size_t len, int flags, void *src, socklen_t *alen)
{
    if (!g_on)
        probe_init();
    ssize_t r = real_recvfrom ? real_recvfrom(fd, buf, len, flags, src, alen)
                              : recv(fd, buf, len, flags);
    if (g_on == 1)
        emit(fd, buf, r, "recvfrom");
    return r;
}

__attribute__((destructor)) static void probe_fini(void)
{
    if (g_fd >= 0)
        close(g_fd);
}
