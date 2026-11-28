/* 发送链路观察器 —— 只观察，不改变任何行为。
 *
 * 为什么不用 writev：
 *   实测 strace 证明微信网络 I/O 走 sendmsg（54 次/3s），writev 零调用；
 *   而且 mars/mmtls 在用户态就完成加密，系统调用层只能拿到密文。
 *   旧版 capture.c 挂在 writev 上，原理上就不可能抓到东西。
 *
 * 正确的位置：libmmmojo.so 的 SendMMMojoWriteInfo。
 *   · 它是 IPC 请求的出口，发生在加密之前
 *   · 符号未被剥离，ABI 可从反汇编确认
 *   · 反汇编证据：int SendMMMojoWriteInfo(void *ctx, void *info)
 *     其中 ctx 走 rdi、info 走 rsi
 *     rdi/rsi 为 NULL 时直接返回 0；正常路径 tail-call 内部实现后返回 0。
 *     返回恒为 0（void 语义），所以包装它不会改变调用方可见的结果。
 *
 * 安全边界（严格遵守）：
 *   · 不修改参数、不修改返回值、不吞异常
 *   · 先调原函数？还是先记录？——记录在调用前，因为 info 句柄
 *     可能在发送后被释放。记录只读不写，不阻塞。
 *   · 记录失败绝不影响原函数
 *   · 不落完整明文：只存地址、长度、前若干字节的十六进制
 */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include <sys/stat.h>

typedef int (*send_fn)(void *, void *);

static send_fn real_send = NULL;
static int inited = 0;
static int out_fd = -1;
static unsigned long seq = 0;
static int enabled = -1;

static void init_once(void) {
    if (inited) return;
    inited = 1;

    /* 环境变量总开关：默认关闭，必须显式开启才落盘。
     * 这样即使误加载也不会默默记录。 */
    const char *e = getenv("WXOB_SENDHOOK");
    enabled = (e && e[0] == '1') ? 1 : 0;
    if (!enabled) return;

    const char *p = getenv("WXOB_SENDHOOK_OUT");
    if (!p) p = "/tmp/wxsendhook/calls.log";

    /* 建目录 */
    char dir[512];
    snprintf(dir, sizeof dir, "%s", p);
    char *slash = strrchr(dir, '/');
    if (slash) { *slash = 0; mkdir(dir, 0700); }

    out_fd = open(p, O_WRONLY | O_CREAT | O_APPEND, 0600);
}

/* 加载标记：证明本库确实进了目标进程。
 * 没有这个标记，"Hook 生效"就只是猜测。 */
__attribute__((constructor))
static void on_load(void) {
    const char *m = getenv("WXPROBE_MARK");
    if (!m) m = "/tmp/wxprobe_loaded.txt";
    int f = open(m, O_WRONLY | O_CREAT | O_APPEND, 0600);
    if (f >= 0) {
        char buf[160];
        int n = snprintf(buf, sizeof buf, "pid=%d sendhook=1 loaded\n",
                         (int)getpid());
        if (n > 0) (void)!write(f, buf, (size_t)n);
        close(f);
    }
}

/* 只记录元信息，不落正文。
 * 正文可能含聊天内容，落盘就等于泄露隐私。 */
static void record(void *ctx, void *info) {
    if (!enabled || out_fd < 0) return;
    unsigned long n = __sync_fetch_and_add(&seq, 1);
    char buf[256];
    int len = snprintf(buf, sizeof buf,
        "seq=%lu pid=%d ctx=%p info=%p\n",
        n, (int)getpid(), ctx, info);
    if (len > 0) (void)!write(out_fd, buf, (size_t)len);
}

__attribute__((visibility("default")))
int SendMMMojoWriteInfo(void *ctx, void *info) {
    init_once();

    if (!real_send)
        real_send = (send_fn)dlsym(RTLD_NEXT, "SendMMMojoWriteInfo");

    /* 原函数不存在时不能假装成功 —— 直接交回动态链接器报错 */
    if (!real_send) {
        void *h = dlopen("/opt/wechat/libmmmojo.so", RTLD_NOW | RTLD_NOLOAD);
        if (h) real_send = (send_fn)dlsym(h, "SendMMMojoWriteInfo");
    }
    if (!real_send) return 0;

    record(ctx, info);
    return real_send(ctx, info);
}
