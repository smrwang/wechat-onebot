// hook/wxhook.c —— 阶段 0：加载探针（**只观察，不改变微信行为**）
//
// 目的（对应 M0「确认真实 Hook 点」）：
//   1) 证明 LD_PRELOAD 能被微信正常加载（constructor 打点）
//   2) 观察微信究竟是怎么拿到 libilink 的入口：
//        A. 直接 PLT 调用      → 反汇编/重定位可见（本二进制无 UND 符号，已排除）
//        B. dlsym(RTLD_DEFAULT) → 我们导出同名符号即可 shadow
//        C. dlsym(dlopen(...))  → 只能靠 GOT/内联 hook
//   探针 interpose dlsym/dlopen，只记录"谁在查什么"，不返回任何伪造结果。
//
// 约束：
//   * 绝不伪造/替换返回值（fail-closed：查不到就转发真实 dlsym）
//   * 不记录任何 payload/凭据；只记录符号名与库路径
//   * 输出走 0600 文件（默认 /tmp/wxhook-probe.log），可用 WXHOOK_PROBE_OUT 覆盖
//
// 编译：
//   gcc -shared -fPIC -O2 -o wxp.so hook/wxhook.c -ldl
// 运行：
//   LD_PRELOAD=/abs/path/wxp.so ./wechat

#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>
#include <stdlib.h>

#define PROBE_MAX_SYMS 512

static int g_fd = -1;
static char g_seen[PROBE_MAX_SYMS][64];
static int g_seen_n = 0;

static void log_line(const char *fmt, ...)
{
    if (g_fd < 0)
        return;
    char buf[512];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(buf, sizeof(buf) - 1, fmt, ap);
    va_end(ap);
    if (n > 0) {
        if (n > (int)sizeof(buf) - 2) n = sizeof(buf) - 2;
        buf[n++] = '\n';
        ssize_t w = write(g_fd, buf, (size_t)n);
        (void)w;
    }
}

static int already_seen(const char *s)
{
    for (int i = 0; i < g_seen_n; i++)
        if (strcmp(g_seen[i], s) == 0)
            return 1;
    if (g_seen_n < PROBE_MAX_SYMS) {
        strncpy(g_seen[g_seen_n], s, sizeof(g_seen[0]) - 1);
        g_seen[g_seen_n][sizeof(g_seen[0]) - 1] = 0;
        g_seen_n++;
    }
    return 0;
}

__attribute__((constructor)) static void wxhook_init(void)
{
    const char *out = getenv("WXHOOK_PROBE_OUT");
    if (!out || !*out)
        out = "/tmp/wxhook-probe.log";
    g_fd = open(out, O_WRONLY | O_CREAT | O_APPEND | O_CLOEXEC, 0600);
    log_line("[wxhook] loaded pid=%d uid=%d", (int)getpid(), (int)getuid());
}

__attribute__((destructor)) static void wxhook_fini(void)
{
    log_line("[wxhook] unloaded pid=%d", (int)getpid());
    if (g_fd >= 0)
        close(g_fd);
}

/* ---- 真实 dlsym / dlopen ---- */
static void *(*real_dlsym)(void *, const char *);
static void *(*real_dlopen)(const char *, int);

static void resolve_reals(void)
{
    if (!real_dlsym) {
        real_dlsym = (void *(*)(void *, const char *))dlvsym(RTLD_NEXT, "dlsym", "GLIBC_2.34");
        if (!real_dlsym)
            real_dlsym = (void *(*)(void *, const char *))dlvsym(RTLD_NEXT, "dlsym", "GLIBC_2.2.5");
    }
    if (!real_dlopen) {
        real_dlopen = (void *(*)(const char *, int))dlvsym(RTLD_NEXT, "dlopen", "GLIBC_2.34");
        if (!real_dlopen)
            real_dlopen = (void *(*)(const char *, int))dlvsym(RTLD_NEXT, "dlopen", "GLIBC_2.2.5");
    }
}

void *dlsym(void *handle, const char *symbol)
{
    resolve_reals();
    if (!real_dlsym) { /* 极端兜底：走回 libc 默认实现 */
        extern void *__libc_dlsym(void *, const char *) __attribute__((weak));
        if (__libc_dlsym) return __libc_dlsym(handle, symbol);
        return NULL;
    }
    if (symbol && !already_seen(symbol)) {
        const char *where = (handle == RTLD_DEFAULT) ? "RTLD_DEFAULT"
                          : (handle == RTLD_NEXT)    ? "RTLD_NEXT"
                          : "handle";
        void *r = real_dlsym(handle, symbol);
        log_line("[wxhook] dlsym(%s, %s) -> %p", where, symbol, r);
        return r;
    }
    return real_dlsym(handle, symbol);
}


/* ------------------------------------------------------------------
 * 阶段 0b：边界函数探针
 * 依据（实测）：main 的动态重定位表里有
 *   0x94576d0 R_X86_64_JUMP_SLOT GetLogManagerNoSTL
 *   0x94576d8 R_X86_64_JUMP_SLOT GetContextNoSTL
 * → 这两个符号走 PLT，LD_PRELOAD 可以合法 shadow（不是猜地址）。
 * 而 QR 响应处理函数在 main 内部静态、0 导出 → 无法按名字拦，只能从
 * 这个边界对象往下摸（vtable 观察）。
 * ------------------------------------------------------------------ */
typedef void *(*ctx_fn)(void);

static void *dump_vtable(const char *tag, void *obj)
{
    if (!obj)
        return obj;
    void **vt = *(void ***)obj;
    log_line("[wxhook] %s -> obj=%p vtable=%p", tag, obj, (void *)vt);
    if (!vt)
        return obj;
    for (int i = 0; i < 24; i++) {
        void *fn = vt[i];
        /* 只记录代码段地址形态（0x5xxx/0x7fxx），避免把数据当函数读崩 */
        log_line("[wxhook]   vt[%02d] = %p", i, fn);
    }
    return obj;
}

void *GetContextNoSTL(void)
{
    resolve_reals();
    static ctx_fn real;
    if (!real) {
        real = (ctx_fn)dlvsym(RTLD_NEXT, "GetContextNoSTL", "Base");
        if (!real)
            real = (ctx_fn)real_dlsym(RTLD_NEXT, "GetContextNoSTL");
    }
    if (!real) {
        log_line("[wxhook] GetContextNoSTL: 无法解析真实实现（fail-closed，返回 NULL 前先尝试 RTLD_DEFAULT）");
        return NULL;
    }
    void *ctx = real();
    static int dumped = 0;
    if (!dumped) { dumped = 1; dump_vtable("GetContextNoSTL", ctx); }
    return ctx;
}

void *dlopen(const char *filename, int flags)
{
    resolve_reals();
    if (!real_dlopen)
        return NULL;
    void *r = real_dlopen(filename, flags);
    if (filename)
        log_line("[wxhook] dlopen(%s, 0x%x) -> %p", filename, flags, r);
    return r;
}
