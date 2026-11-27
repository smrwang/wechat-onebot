// hook/wxhook_qr.c —— A1 条件⑤：**pass-through 内联 Hook 验证**
//
// 目的：只验证"能不能在不改变行为的前提下挂上收包处理函数"。
//   * 钩住的是 A1 v5 运行期解析出的真实处理函数（文件内 VA 0x7976260）
//   * 安装前做**字节模式校验**，不匹配就拒绝安装（fail-closed，绝不盲写）
//   * 钩子体 100% 转发：调用 trampoline（原指令 + 跳回），返回原返回值
//   * 只记录调用次数/参数，不解析内容、不提取 payload
//
// 为什么这里可以用固定 VA：
//   0x7976260 是**本版本二进制内**的偏移，且安装前用 16 字节模式校验；
//   版本不符 → 校验失败 → 不安装。升版必须重做签名（见 docs/02 §4.4）。
//
// 编译：gcc -shared -fPIC -O2 -o wxhook_qr.so hook/wxhook_qr.c -ldl -lpthread
// 运行：LD_PRELOAD=/abs/wxhook_qr.so ./wechat

#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <link.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/syscall.h>
#include <time.h>
#include <unistd.h>

#define TARGET_OFF 0x7976260UL /* 真实收包处理函数（A1 v5 运行期解析 + 三次运行稳定） */

/* 期望的函数开头（16 字节）：
 *   41 55            push r13
 *   41 54            push r12
 *   55               push rbp
 *   53               push rbx
 *   48 81 ec ?? ?? ?? ??   sub rsp, imm32
 *   64 48 8b 04 25 28 00 00 00   mov rax, fs:0x28
 */
static const unsigned char PAT[] = {
    0x41, 0x55, 0x41, 0x54, 0x55, 0x53,
    0x48, 0x81, 0xEC, 0, 0, 0, 0,
    0x64, 0x48, 0x8B, 0x04, 0x25, 0x28, 0x00, 0x00, 0x00};
static const unsigned char PMASK[] = {
    1, 1, 1, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1};

static int g_fd = -1;
static int g_installed = 0;
static unsigned long g_calls = 0;
static unsigned long g_target = 0;

typedef int (*handler_t)(void *self, int flag, long len);
handler_t g_tramp __attribute__((visibility("default"))) = NULL;

struct modinfo {
    unsigned long base;
    unsigned long exec_lo, exec_hi; /* 可执行段范围（绝对地址） */
};

static int main_base_cb(struct dl_phdr_info *info, size_t size, void *data)
{
    (void)size;
    struct modinfo *mi = (struct modinfo *)data;
    /* 主可执行文件的 dlpi_name 为空串 */
    if (info->dlpi_name == NULL || info->dlpi_name[0] == '\0') {
        mi->base = (unsigned long)info->dlpi_addr;
        for (int i = 0; i < info->dlpi_phnum; i++) {
            const ElfW(Phdr) *ph = &info->dlpi_phdr[i];
            if (ph->p_type != PT_LOAD || !(ph->p_flags & PF_X))
                continue;
            unsigned long lo = mi->base + ph->p_vaddr;
            unsigned long hi = lo + ph->p_memsz;
            if (lo < mi->exec_lo || mi->exec_lo == 0)
                mi->exec_lo = lo;
            if (hi > mi->exec_hi)
                mi->exec_hi = hi;
        }
        return 1;
    }
    return 0;
}

static void logline(const char *fmt, ...)
{
    if (g_fd < 0)
        return;
    char buf[256];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(buf, sizeof(buf) - 1, fmt, ap);
    va_end(ap);
    if (n > 0) {
        ssize_t w = write(g_fd, buf, (size_t)n);
        (void)w;
    }
}

/* 钩子体：只计数 + **尾跳**转发。
 *
 * 关键（踩过的坑）：不能用 `return g_tramp(...)`——那会多压一个返回地址，
 * 使原函数在 rsp 比预期低 8 字节的情况下继续执行 → 栈错位 → 崩。
 * 正确做法是保存参数、记录、恢复参数，然后 **jmp** 到 trampoline，
 * 这样进入原函数时的 rsp 与未被 hook 时完全一致。
 */
__attribute__((used)) void log_it(void *self, int flag, long len)
{
    g_calls++;
    if (g_calls <= 5)
        logline("CALL n=%lu tid=%ld self=%p flag=%d len=%ld\n",
                g_calls, (long)syscall(SYS_gettid), self, flag, len);
}

__attribute__((naked)) static int hooked(void *self, int flag, long len)
{
    __asm__ volatile(
        "pushq %rdi\n\t"
        "pushq %rsi\n\t"
        "pushq %rdx\n\t"
        "call log_it\n\t"
        "popq %rdx\n\t"
        "popq %rsi\n\t"
        "popq %rdi\n\t"
        "movq g_tramp@GOTPCREL(%rip), %rax\n\t"
        "movq (%rax), %rax\n\t"
        "jmp *%rax\n\t");
}

static int pattern_ok(unsigned long addr)
{
    const unsigned char *p = (const unsigned char *)addr;
    for (size_t i = 0; i < sizeof(PAT); i++) {
        if (PMASK[i] && p[i] != PAT[i])
            return 0;
    }
    return 1;
}

/* 写 5 字节 jmp rel32；stolen = 前 5 字节（本函数开头是 3 条 push，均为 1 字节，
 * 不含 RIP 相对寻址，可安全搬运） */
static int install(unsigned long addr)
{
    if (!pattern_ok(addr)) {
        logline("REFUSE pattern mismatch at 0x%lx\n", addr);
        return 0;
    }
    unsigned long pg = addr & ~0xFFFUL;
    if (mprotect((void *)pg, 0x2000, PROT_READ | PROT_WRITE | PROT_EXEC) != 0) {
        logline("REFUSE mprotect failed\n");
        return 0;
    }

    /* trampoline：stolen 5 字节 + jmp back */
    unsigned char *t = mmap(NULL, 4096, PROT_READ | PROT_WRITE | PROT_EXEC,
                            MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    if (t == MAP_FAILED) {
        logline("REFUSE trampoline mmap failed\n");
        return 0;
    }
    /* 关键：CET/IBT 下间接跳转的目标必须以 endbr64 开头，否则 SIGSEGV。
     * 本机 gcc 默认 -fcf-protection（hooked 首字节就是 f3 0f 1e fa），
     * 所以 trampoline 也必须补 endbr64。 */
    const unsigned char endbr[4] = {0xF3, 0x0F, 0x1E, 0xFA};
    memcpy(t, endbr, 4);
    memcpy(t + 4, (void *)addr, 5); /* stolen */
    t[9] = 0xE9;                    /* jmp rel32 back */
    int32_t back = (int32_t)((addr + 5) - ((unsigned long)t + 14));
    memcpy(t + 10, &back, 4);
    g_tramp = (handler_t)t;

    /* patch: jmp hooked */
    unsigned char patch[5];
    patch[0] = 0xE9;
    int32_t rel = (int32_t)((unsigned long)hooked - (addr + 5));
    memcpy(patch + 1, &rel, 4);

    memcpy((void *)addr, patch, 5);
    __builtin___clear_cache((char *)addr, (char *)addr + 5);

    mprotect((void *)pg, 0x2000, PROT_READ | PROT_EXEC);
    logline("INSTALLED target=0x%lx tramp=%p\n", addr, (void *)t);
    g_installed = 1;
    return 1;
}

__attribute__((constructor)) static void init(void)
{
    const char *p = getenv("WXHOOK_OUT");
    if (!p || !*p)
        p = "/tmp/wxhook_qr.log";
    g_fd = open(p, O_WRONLY | O_CREAT | O_APPEND | O_CLOEXEC, 0600);
    if (getenv("WXHOOK_DISABLE")) {
        logline("disabled by env\n");
        return;
    }
    struct modinfo mi;
    memset(&mi, 0, sizeof(mi));
    dl_iterate_phdr(main_base_cb, &mi);
    if (!mi.base) {
        logline("REFUSE cannot resolve main base\n");
        return;
    }
    g_target = mi.base + TARGET_OFF;
    logline("base=0x%lx target=0x%lx exec=[0x%lx,0x%lx)\n",
            mi.base, g_target, mi.exec_lo, mi.exec_hi);
    /* 关键安全门：目标必须落在主程序的可执行段内，否则**不读、不写**
     * （否则被 LD_PRELOAD 注入到别的程序时会读未映射内存 → SEGV） */
    if (g_target < mi.exec_lo || g_target + 32 > mi.exec_hi) {
        logline("REFUSE target outside exec segment (not wechat?)\n");
        return;
    }
    install(g_target);
}

__attribute__((destructor)) static void fini(void)
{
    logline("EXIT installed=%d calls=%lu\n", g_installed, g_calls);
    if (g_fd >= 0)
        close(g_fd);
}
