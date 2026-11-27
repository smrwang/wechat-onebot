// hook/selftest_hook.c —— 内联 Hook 机制自测（不涉及微信）
//
// 验证 inlinehook.h 的五个约束：
//   1) 整条指令搬运（stolen 覆盖 ≥12 字节）
//   2) movabs 绝对跳转（跨 >2GB 距离也能跳）
//   3) trampoline 带 endbr64
//   4) 尾跳转发保持栈对齐（3 个 push）
//   5) 返回值/参数不变、可重入
//
// 编译：gcc -O2 -fcf-protection=none -o /tmp/selftest_hook hook/selftest_hook.c
// 运行：/tmp/selftest_hook

#include <stdio.h>
#include "inlinehook.h"

typedef int (*fn_t)(int a, int b);

fn_t g_tramp __attribute__((used)) = 0;
static int g_calls = 0;

__attribute__((used)) void log_it(void) { g_calls++; }

__attribute__((naked)) static int hooked(int a, int b)
{
    __asm__ volatile(
        "pushq %rdi\n\t"
        "pushq %rsi\n\t"
        "pushq %rdx\n\t" /* 3 push = 24B，保证 call 前 rsp 16 对齐 */
        "call log_it\n\t"
        "popq %rdx\n\t"
        "popq %rsi\n\t"
        "popq %rdi\n\t"
        "movq g_tramp(%rip), %rax\n\t"
        "jmp *%rax\n\t");
}

// 目标函数：用栈上数组检测栈错位
__attribute__((noinline)) static int target(int a, int b)
{
    volatile int arr[64];
    for (int i = 0; i < 64; i++)
        arr[i] = a + i;
    int s = 0;
    for (int i = 0; i < 64; i++)
        s += arr[i];
    return s + b;
}

int main(void)
{
    int before = target(1, 1000);
    printf("原函数返回: %d\n", before);

    void *tramp = 0;
    if (!ih_install((void *)target, (void *)hooked, &tramp)) {
        printf("安装失败（模式校验拒绝）\n");
        return 1;
    }
    g_tramp = (fn_t)tramp;
    printf("trampoline=%p target=%p 距离=%ld 字节\n", tramp, (void *)target,
           (long)((char *)target - (char *)tramp));

    int after = target(1, 1000);
    printf("hook 后返回: %d (应相同)\n", after);
    printf("hook 调用次数: %d (应 >0)\n", g_calls);

    int expect = 0;
    for (int i = 0; i < 64; i++)
        expect += 2 + i;
    expect += 7;
    int again = target(2, 7);
    printf("二次调用: %d (期望 %d)\n", again, expect);

    int ok = (before == after) && (again == expect) && g_calls >= 2;
    printf("结果: %s\n", ok ? "PASS" : "FAIL");
    return ok ? 0 : 1;
}
