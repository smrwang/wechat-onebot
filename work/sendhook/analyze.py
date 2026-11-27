#!/usr/bin/env python3
"""分析 capture.so 的产物，找出可能的 MMojo 发送请求体。

用法：
    python3 analyze.py /tmp/wxcap
    python3 analyze.py /tmp/wxcap --grep test-3

判据：
  · MMojo 是命名的共享内存/管道协议，请求体通常以固定魔数或长度前缀开头
  · 明文文本（比如你发的那条消息内容）会以 UTF-8 原样出现在载荷里
  · 找到含目标文本的载荷 → 它就是待解的那个请求体
"""
import sys, os, struct, glob

def read_pkt(path):
    """解析 capture.so 写出的文件格式：[fd][cnt][len]*cnt[payload]*cnt"""
    d = open(path, 'rb').read()
    if len(d) < 8:
        return None
    fd, cnt = struct.unpack_from('<II', d, 0)
    off = 8
    lens = []
    for _ in range(cnt):
        if off + 4 > len(d):
            return None
        (ln,) = struct.unpack_from('<I', d, off)
        off += 4
        lens.append(ln)
    segs = []
    for ln in lens:
        if off + ln > len(d):
            return None
        segs.append(d[off:off + ln])
        off += ln
    return {'fd': fd, 'segs': segs, 'total': sum(lens), 'path': path}

def main():
    d = sys.argv[1] if len(sys.argv) > 1 else '/tmp/wxcap'
    target = None
    if '--grep' in sys.argv:
        target = sys.argv[sys.argv.index('--grep') + 1].encode()

    files = sorted(glob.glob(os.path.join(d, '*.bin')))
    if not files:
        print(f"{d} 里没有 .bin —— 抓包还没产生数据")
        print("检查：LD_PRELOAD 是否生效、微信是否重启过、有没有发消息")
        return 1

    print(f"共 {len(files)} 个载荷\n")
    hits = []
    for p in files:
        pk = read_pkt(p)
        if not pk:
            continue
        blob = b''.join(pk['segs'])
        tag = ''
        if target and target in blob:
            tag = '  <<< 含目标文本'
            hits.append(p)
        # 打印可读片段预览
        printable = bytes(c if 32 <= c < 127 else 46 for c in blob[:64])
        print(f"{os.path.basename(p)}  fd={pk['fd']}  {pk['total']}B{tag}")
        print(f"    {printable.decode('ascii', 'replace')}")
    print()
    if target:
        if hits:
            print(f"命中 {len(hits)} 个——这些就是待解构的 MMojo 请求体：")
            for h in hits:
                print(f"  {h}")
            print("\n下一步：对命中文件做 protobuf 字段猜测（varint 解析 + 字符串提取）")
            # 对第一个命中做粗略的字段扫描
            pk = read_pkt(hits[0])
            blob = b''.join(pk['segs'])
            print(f"\n{hits[0]} 的 UTF-8 字符串片段：")
            cur = []
            for b in blob:
                if 32 <= b < 127 or b >= 0x80:
                    cur.append(b)
                else:
                    if len(cur) >= 4:
                        try:
                            print(f"  {bytes(cur).decode('utf-8')!r}")
                        except UnicodeDecodeError:
                            pass
                    cur = []
            if len(cur) >= 4:
                try:
                    print(f"  {bytes(cur).decode('utf-8')!r}")
                except UnicodeDecodeError:
                    pass
        else:
            print(f"没有命中 {target!r}")
            print("可能原因：消息还没发、或走了别的写路径（sendto 而非 writev）")
    return 0

if __name__ == '__main__':
    sys.exit(main())
