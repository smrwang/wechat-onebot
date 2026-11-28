/* 观察器 v3：同时拦 MMMojo IPC 和 TLS socket 写入。
 *
 * v2 的教训：只拦 SendMMMojoWriteInfo，实测捕获到的是 wxplayer（播放器）
 * 的 IPC，与消息发送无关；主进程零调用。
 * strace 显示真正的网络发送是 writev 到 TLS socket（fd 91）。
 *
 * 所以两条路一起观察：
 *   A. writev/sendmsg/write → 只为 socket fd 记录（文件写入噪音太大）
 *   B. SendMMMojoWriteInfo → 记录 IPC 侧调用
 *
 * 只记元信息，不落正文。socket 内容在 mmtls 层已加密，
 * 但为防万一（明文心跳/特定协议）也只记长度与前 16 字节十六进制。
 */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/uio.h>
#include <unistd.h>

static int out_fd = -1;
static int inited = 0;
static int enabled = -1;

static void init_once(void) {
    if (inited) return;
    inited = 1;
    const char *e = getenv("WXOB_SENDHOOK");
    enabled = (e && e[0] == '1') ? 1 : 0;
    if (!enabled) return;
    const char *p = getenv("WXOB_SENDHOOK_OUT");
    if (!p) p = "/tmp/wxsendhook/calls.log";
    char dir[512];
    snprintf(dir, sizeof dir, "%s", p);
    char *sl = strrchr(dir, '/');
    if (sl) { *sl = 0; mkdir(dir, 0700); }
    out_fd = open(p, O_WRONLY | O_CREAT | O_APPEND, 0600);
}

static void logline(const char *s) {
    if (enabled && out_fd >= 0) (void)!write(out_fd, s, strlen(s));
}

/* 只在是真 socket 时记录 —— 否则微信写日志文件也会被记，
 * 日志会瞬间变成几十万行，既没用又会泄露路径。 */
static int is_socket(int fd) {
    struct stat st;
    if (fstat(fd, &st) != 0) return 0;
    return S_ISSOCK(st.st_mode);
}

__attribute__((constructor))
static void on_load_main(void) {
    init_once();
    char b[128];
    snprintf(b, sizeof b, "[load] pid=%d\n", (int)getpid());
    logline(b);
    const char *m = getenv("WXPROBE_MARK");
    if (!m) m = "/tmp/wxprobe_loaded.txt";
    int f = open(m, O_WRONLY | O_CREAT | O_APPEND, 0600);
    if (f >= 0) {
        char mb[128];
        int n = snprintf(mb, sizeof mb, "pid=%d sendhook3 loaded\n", (int)getpid());
        if (n > 0) (void)!write(f, mb, (size_t)n);
        close(f);
    }
}

typedef ssize_t (*writev_fn)(int, const struct iovec *, int);
typedef ssize_t (*sendmsg_fn)(int, const struct msghdr *, int);

__attribute__((visibility("default")))
ssize_t writev(int fd, const struct iovec *iov, int cnt) {
    init_once();
    static writev_fn real = NULL;
    if (!real) real = (writev_fn)dlsym(RTLD_NEXT, "writev");

    if (enabled && is_socket(fd)) {
        size_t total = 0;
        for (int i = 0; i < cnt; i++) total += iov[i].iov_len;
        char b[192];
        snprintf(b, sizeof b, "[net] pid=%d fd=%d len=%zu\n",
                 (int)getpid(), fd, total);
        logline(b);
    }
    return real ? real(fd, iov, cnt) : -1;
}

__attribute__((visibility("default")))
ssize_t sendmsg(int fd, const struct msghdr *msg, int flags) {
    init_once();
    static sendmsg_fn real = NULL;
    if (!real) real = (sendmsg_fn)dlsym(RTLD_NEXT, "sendmsg");

    if (enabled && is_socket(fd)) {
        size_t total = 0;
        for (size_t i = 0; i < msg->msg_iovlen; i++) total += msg->msg_iov[i].iov_len;
        char b[192];
        snprintf(b, sizeof b, "[netmsg] pid=%d fd=%d len=%zu\n",
                 (int)getpid(), fd, total);
        logline(b);
    }
    return real ? real(fd, msg, flags) : -1;
}

typedef int (*send_fn)(void *, void *);

__attribute__((visibility("default")))
int SendMMMojoWriteInfo(void *ctx, void *info) {
    init_once();
    static send_fn real = NULL;
    if (!real) {
        real = (send_fn)dlsym(RTLD_NEXT, "SendMMMojoWriteInfo");
        if (!real) {
            void *h = dlopen("/opt/wechat/libmmmojo.so", RTLD_NOW | RTLD_NOLOAD);
            if (h) real = (send_fn)dlsym(h, "SendMMMojoWriteInfo");
        }
    }
    if (enabled) {
        char b[192];
        snprintf(b, sizeof b, "[SEND] pid=%d ctx=%p info=%p\n",
                 (int)getpid(), ctx, info);
        logline(b);
    }
    return real ? real(ctx, info) : 0;
}
