/* 最小验证：只证明 LD_PRELOAD 能进微信进程，不做任何拦截。
 * 一旦加载就写一个标记文件，然后什么都不做。 */
#define _GNU_SOURCE
#include <stdio.h>
#include <unistd.h>
#include <fcntl.h>
#include <string.h>
#include <stdlib.h>

__attribute__((constructor))
static void on_load(void) {
    const char *m = getenv("WXPROBE_MARK");
    if (!m) m = "/tmp/wxprobe_loaded.txt";
    int f = open(m, O_WRONLY|O_CREAT|O_APPEND, 0600);
    if (f >= 0) {
        char buf[256];
        int n = snprintf(buf, sizeof buf, "pid=%d uid=%d loaded\n", (int)getpid(), (int)getuid());
        (void)!write(f, buf, n);
        close(f);
    }
}
