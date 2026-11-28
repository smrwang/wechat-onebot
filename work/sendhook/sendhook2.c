/* 观察器 v2：记录 MMMojo 全链路，判断真正的发送时机。
 *
 * v1 只包了 SendMMMojoWriteInfo，加载成功但零调用 ——
 * 说明登录/心跳不走这条路。要区分"没触发"和"hook 没生效"，
 * 必须同时观察 Create/Set/Send 三个环节。
 *
 * 安全：全部只读观察，不改参数、不改返回值、不吞异常。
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

static void flush(const char *s) { size_t n=strlen(s); (void)!write(out_fd,s,n); }

static void init_once(void) {
    if (inited) return;
    inited = 1;
    const char *e = getenv("WXOB_SENDHOOK");
    enabled = (e && e[0]=='1') ? 1 : 0;
    if (!enabled) return;
    const char *p = getenv("WXOB_SENDHOOK_OUT");
    if (!p) p = "/tmp/wxsendhook/calls.log";
    char dir[512]; snprintf(dir,sizeof dir,"%s",p);
    char *sl = strrchr(dir,'/'); if (sl) { *sl=0; mkdir(dir,0700); }
    out_fd = open(p, O_WRONLY|O_CREAT|O_APPEND, 0600);
}

#define LOG(fmt, ...) do { if (enabled && out_fd>=0) { \
    char _b[256]; int _n=snprintf(_b,sizeof _b,fmt "\n", __VA_ARGS__); \
    if(_n>0) flush(_b);} } while(0)

__attribute__((constructor))
static void on_load(void) {
    const char *m = getenv("WXPROBE_MARK");
    if (!m) m = "/tmp/wxprobe_loaded.txt";
    int f = open(m, O_WRONLY|O_CREAT|O_APPEND, 0600);
    if (f>=0){ char b[128]; int n=snprintf(b,sizeof b,"pid=%d sendhook2 loaded\n",(int)getpid());
        if(n>0)(void)!write(f,b,(size_t)n);
        close(f);} 
    init_once();
    LOG("[load] pid=%d", (int)getpid());
}

typedef void *(*create_fn)(void);
typedef void  (*setpipe_fn)(void *, unsigned long long);
typedef int   (*send_fn)(void *, void *);

__attribute__((visibility("default")))
void *CreateMMMojoWriteInfo(void) {
    init_once();
    create_fn r = (create_fn)dlsym(RTLD_NEXT, "CreateMMMojoWriteInfo");
    void *p = r ? r() : NULL;
    LOG("[create] pid=%d handle=%p", (int)getpid(), p);
    return p;
}

__attribute__((visibility("default")))
void SetMMMojoWriteInfoMessagePipe(void *info, unsigned long long pipe) {
    init_once();
    setpipe_fn r = (setpipe_fn)dlsym(RTLD_NEXT, "SetMMMojoWriteInfoMessagePipe");
    LOG("[setpipe] pid=%d info=%p pipe=0x%llx", (int)getpid(), info, pipe);
    if (r) r(info, pipe);
}

__attribute__((visibility("default")))
int SendMMMojoWriteInfo(void *ctx, void *info) {
    init_once();
    send_fn r = (send_fn)dlsym(RTLD_NEXT, "SendMMMojoWriteInfo");
    if (!r) { void*h=dlopen("/opt/wechat/libmmmojo.so",RTLD_NOW|RTLD_NOLOAD);
              if(h) r=(send_fn)dlsym(h,"SendMMMojoWriteInfo"); }
    /* 不调用 GetMMMojoWriteInfoRequest：
     * 反汇编显示其第二参数是 32 位整数（mov %esi,%r14d），不是指针。
     * 在语义未知时调用它，是为了拿长度而冒崩溃风险 —— 不值得。
     * 先只证明"调用发生了"，长度可以从 info 句柄结构另行分析。 */
    LOG("[SEND] pid=%d ctx=%p info=%p", (int)getpid(), ctx, info);
    return r ? r(ctx, info) : 0;
}
