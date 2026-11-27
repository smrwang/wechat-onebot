// hook/inlinehook.h —— 极简 x86-64 内联 Hook 工具（教学级，仅覆盖本项目用到的指令形态）
//
// 设计约束（每条都来自实测踩坑）：
//   1. 跳转必须用 `movabs $imm64,%rax; jmp *%rax`（12B），不能用 rel32 ——
//      目标（主程序 0x55…）与 .so（0x7f…）常相距 >2GB，rel32 会截断成垃圾地址。
//   2. 必须按**整条指令**搬运（stolen），只偷固定字节数会把指令切断 → SIGSEGV。
//   3. trampoline 首字节要放 endbr64（CET/IBT 下间接跳转目标必须有）。
//   4. 安装前做字节模式校验，不匹配就拒绝（fail-closed）。
//   5. 补丁后用 nop 填满被覆盖的剩余字节，避免执行到半条指令。
#ifndef INLINEHOOK_H
#define INLINEHOOK_H

#include <stdint.h>
#include <string.h>
#include <sys/mman.h>

/* movabs $imm64,%r11 (10B) + jmp *%r11 (3B) = 13B
 * 为什么用 r11 而不是 rax：函数入口处 rax 可能承载"栈保护 canary"等活值
 * （实测踩坑：用 rax 做跳转会覆盖 canary → __stack_chk_fail）。
 * r11 是 caller-saved 暂存寄存器，函数入口处一定不被用作参数。 */
#define IH_PATCH_LEN 13

// 返回从 addr 起、覆盖至少 need 字节所需的整条指令长度；失败返回 0
static inline size_t ih_stolen_len(const unsigned char *p, size_t need)
{
    size_t off = 0;
    while (off < need) {
        unsigned char b = p[off];
        size_t n = 0;
        if (b == 0xF3 && p[off + 1] == 0x0F && p[off + 2] == 0x1E && p[off + 3] == 0xFA)
            n = 4; /* endbr64 */
        else if (b >= 0x50 && b <= 0x57)
            n = 1; /* push r64 */
        else if (b == 0x53 || b == 0x55 || b == 0x56 || b == 0x57)
            n = 1;
        else if (b >= 0x58 && b <= 0x5F)
            n = 1; /* pop r64 */
        else if (b == 0x90)
            n = 1; /* nop */
        else if (b == 0x41 && p[off + 1] >= 0x50 && p[off + 1] <= 0x57)
            n = 2; /* push r8-r15 */
        else if (b == 0x41 && p[off + 1] >= 0x58 && p[off + 1] <= 0x5F)
            n = 2; /* pop r8-r15 */
        else if (b == 0x48 && p[off + 1] == 0x81 && p[off + 2] == 0xEC)
            n = 7; /* sub rsp, imm32 */
        else if (b == 0x48 && p[off + 1] == 0x83 && p[off + 2] == 0xEC)
            n = 4; /* sub rsp, imm8 */
        else if (b == 0x48 && p[off + 1] == 0x89 && (p[off + 2] & 0xC7) == 0xE5)
            n = 3; /* mov rbp, rsp */
        else if (b == 0x64 && p[off + 1] == 0x48 && p[off + 2] == 0x8B)
            n = 9; /* mov rax, fs:0x28 */
        else if (b == 0x48 && p[off + 1] == 0xB8)
            n = 10; /* movabs rax, imm64 */
        else if (b == 0x48 && p[off + 1] == 0x8D)
            n = 7; /* lea r64, [rip+disp32] */
        else if (b == 0xE8 || b == 0xE9)
            n = 5; /* call/jmp rel32 */
        else
            return 0; /* 未知指令 → 拒绝（fail-closed） */
        off += n;
    }
    return off;
}

// 在 target 处安装跳转到 hookfn 的内联钩子；成功返回 trampoline 指针
static inline void *ih_install(void *target, void *hookfn, void **out_tramp)
{
    unsigned char *addr = (unsigned char *)target;
    size_t stolen = ih_stolen_len(addr, IH_PATCH_LEN);
    if (!stolen || stolen > 32)
        return 0;

    unsigned long pg = (unsigned long)addr & ~0xFFFUL;
    size_t span = (((unsigned long)addr + stolen + 0x1000) & ~0xFFFUL) - pg;
    if (mprotect((void *)pg, span, PROT_READ | PROT_WRITE | PROT_EXEC) != 0)
        return 0;

    unsigned char *t = mmap(NULL, 4096, PROT_READ | PROT_WRITE | PROT_EXEC,
                            MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
    if (t == MAP_FAILED)
        return 0;

    size_t o = 0;
    t[o++] = 0xF3; /* endbr64 */
    t[o++] = 0x0F;
    t[o++] = 0x1E;
    t[o++] = 0xFA;
    memcpy(t + o, addr, stolen);
    o += stolen;
    /* movabs $addr+stolen, %r11 ; jmp *%r11 */
    t[o++] = 0x49;
    t[o++] = 0xBB;
    uint64_t back = (uint64_t)(addr + stolen);
    memcpy(t + o, &back, 8);
    o += 8;
    t[o++] = 0x41;
    t[o++] = 0xFF;
    t[o++] = 0xE3;

    /* 打补丁：movabs $hookfn, %rax ; jmp *%rax */
    unsigned char patch[IH_PATCH_LEN];
    patch[0] = 0x49;
    patch[1] = 0xBB;
    uint64_t dest = (uint64_t)hookfn;
    memcpy(patch + 2, &dest, 8);
    patch[10] = 0x41;
    patch[11] = 0xFF;
    patch[12] = 0xE3;
    memcpy(addr, patch, IH_PATCH_LEN);
    for (size_t i = IH_PATCH_LEN; i < stolen; i++)
        addr[i] = 0x90;
    __builtin___clear_cache((char *)addr, (char *)addr + stolen);

    mprotect((void *)pg, span, PROT_READ | PROT_EXEC);
    *out_tramp = t;
    return t;
}

#endif /* INLINEHOOK_H */
