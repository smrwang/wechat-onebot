/* 观察器 v4：完整记录 MMMojo 发送链路 + 请求体结构。
 *
 * v3 的教训：只记 "谁调了 Send" 不足以重放。
 * 要重放一次发送，必须知道：
 *   · info 句柄由 Create 创建（生命周期起点）
 *   · pipe / 目标由 Set* 设置
 *   · 请求体内容与长度由 GetRequest 取出
 *
 * 所以 v4 记录 Create → Set* → GetRequest → Send → Remove 全序列，
 * 并在 Send 时调用 GetMMMojoWriteInfoRequest 取请求体头部做结构分析。
 *
 * GetMMMojoWriteInfoRequest ABI（反汇编证据）:
 *   void *GetMMMojoWriteInfoRequest(void *info, uint32_t want_len)
 *     rdi = info 对象，[0] 是类型标签(1..4)，[0x18] 是数据区
 *     esi = 期望读取的字节数（0 = 用内部已有长度）
 *     返回 rax = 数据指针，失败返回 NULL
 *
 * 安全边界：
 *   · 所有 hook 先调原函数（或按原语义调用），只在旁路记录
 *   · 记录失败绝不影响主流程（全部 try 风格，错误直接忽略）
 *   · 只落前 64 字节十六进制，避免完整正文进日志
 *   · 总开关默认关闭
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
static unsigned long seq = 0;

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

static void emit(const char *s) {
    if (enabled && out_fd >= 0) (void)!write(out_fd, s, strlen(s));
}

/* 把前 n 字节转成 hex，最多 maxb 字节 */
static void hexhead(char *dst, size_t dstsz, const unsigned char *src, size_t n, size_t maxb) {
    size_t k = n < maxb ? n : maxb;
    size_t o = 0;
    for (size_t i = 0; i < k && o + 3 < dstsz; i++)
        o += (size_t)snprintf(dst + o, dstsz - o, "%02x", src[i]);
    dst[o] = 0;
}

__attribute__((constructor))
static void on_load(void) {
    init_once();
    char b[128];
    snprintf(b, sizeof b, "[load] pid=%d v4\n", (int)getpid());
    emit(b);
    const char *m = getenv("WXPROBE_MARK");
    if (!m) m = "/tmp/wxprobe_loaded.txt";
    int f = open(m, O_WRONLY | O_CREAT | O_APPEND, 0600);
    if (f >= 0) {
        char mb[80];
        int n = snprintf(mb, sizeof mb, "pid=%d v4\n", (int)getpid());
        if (n > 0) (void)!write(f, mb, (size_t)n);
        close(f);
    }
}

typedef void *(*create_fn)(void);
typedef void  (*setpipe_fn)(void *, unsigned long long);
typedef void *(*getreq_fn)(void *, unsigned int);
typedef int   (*send_fn)(void *, void *);
typedef void  (*remove_fn)(void *);

#define RESOLVE(type, var, name) \
    static type var; \
    if (!var) { var = (type)dlsym(RTLD_NEXT, name); \
        if (!var) { void *h = dlopen("/opt/wechat/libmmmojo.so", RTLD_NOW|RTLD_NOLOAD); \
                    if (h) var = (type)dlsym(h, name); } }

__attribute__((visibility("default")))
void *CreateMMMojoWriteInfo(void) {
    init_once();
    RESOLVE(create_fn, real_create, "CreateMMMojoWriteInfo")
    void *p = real_create ? real_create() : NULL;
    if (enabled) { char b[128]; snprintf(b, sizeof b, "[create] pid=%d h=%p\n", (int)getpid(), p); emit(b); }
    return p;
}

__attribute__((visibility("default")))
void SetMMMojoWriteInfoMessagePipe(void *info, unsigned long long pipe) {
    init_once();
    RESOLVE(setpipe_fn, real_setpipe, "SetMMMojoWriteInfoMessagePipe")
    if (enabled) { char b[160]; snprintf(b, sizeof b,
        "[setpipe] pid=%d h=%p pipe=0x%llx\n", (int)getpid(), info, pipe); emit(b); }
    if (real_setpipe) real_setpipe(info, pipe);
}

__attribute__((visibility("default")))
void *GetMMMojoWriteInfoRequest(void *info, unsigned int want) {
    init_once();
    RESOLVE(getreq_fn, real_getreq, "GetMMMojoWriteInfoRequest")
    if (enabled) { char b[160]; snprintf(b, sizeof b,
        "[getreq] pid=%d h=%p want=%u\n", (int)getpid(), info, want); emit(b); }
    return real_getreq ? real_getreq(info, want) : NULL;
}

__attribute__((visibility("default")))
int SendMMMojoWriteInfo(void *ctx, void *info) {
    init_once();
    RESOLVE(send_fn, real_send, "SendMMMojoWriteInfo")

    unsigned long n = __sync_fetch_and_add(&seq, 1);
    if (enabled) {
        char b[192];
        snprintf(b, sizeof b, "[SEND] seq=%lu pid=%d ctx=%p info=%p\n",
                 n, (int)getpid(), ctx, info);
        emit(b);

        /* 取请求体做结构分析 —— 只能只读，不能调用 GetMMMojoWriteInfoRequest。
         *
         * 为什么不能调：反汇编 3e377-3e38a 显示它会
         *     movups %xmm0,0x18(%rbx)   ← 把数据区清零
         *     movb   $0x1,0x10(%rbx)    ← 置"已取"标志
         * 也就是"清缓存 → 若 want>0 重新拉 → 否则返回缓存(此刻为 NULL)"。
         * 在 Send 前调用它会把待发内容清空 —— 直接破坏发送。
         * 这违反"不修改原函数行为"，所以改成直接读结构体字段。
         */
        if (info) {
            /* 结构布局来自反汇编：
             *   [0x00] uint32 类型标签(1..4)
             *   [0x10] uint8  已取标志
             *   [0x18] ptr    数据指针
             *   [0x28] size_t 数据长度
             */
            uint32_t tag = *(uint32_t *)info;
            if (tag >= 1 && tag <= 4) {
                unsigned char *base = (unsigned char *)info;
                void *data = *(void **)(base + 0x18);
                size_t dlen = *(size_t *)(base + 0x28);
                char hx[200] = {0};
                /* 防御：指针可能为空、长度可能离谱。
                 * 用 /proc/self/maps 无法负担，所以用保守区间判断：
                 * 长度合理 + 非空 + 不落在低地址（< 0x10000 一定是坏指针）。 */
                if (data && (uintptr_t)data > 0x10000 && dlen > 0 && dlen < (16u << 20))
                    hexhead(hx, sizeof hx, (const unsigned char *)data, dlen, 32);
                char lb[384];
                snprintf(lb, sizeof lb,
                    "[body] seq=%lu tag=%u ptr=%p len=%zu head32=%s\n",
                    n, tag, data, dlen, hx);
                emit(lb);
            }
        }
    }
    return real_send ? real_send(ctx, info) : 0;
}

__attribute__((visibility("default")))
void RemoveMMMojoWriteInfo(void *info) {
    init_once();
    RESOLVE(remove_fn, real_remove, "RemoveMMMojoWriteInfo")
    if (enabled) { char b[128]; snprintf(b, sizeof b,
        "[remove] pid=%d h=%p\n", (int)getpid(), info); emit(b); }
    if (real_remove) real_remove(info);
}
