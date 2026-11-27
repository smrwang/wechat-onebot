#!/usr/bin/env python3
"""在目标进程内存中搜索 QR 登录 URL（数据级提取验证，无任何屏幕/图像参与）"""
import re, sys, os

pid = int(sys.argv[1])
pat = re.compile(rb'[ -~]{8,160}')
needles = [b'login.weixin.qq.com', b'weixin.qq.com/x/', b'qrcode']
hits = {}

with open(f'/proc/{pid}/maps') as f:
    regions = []
    for line in f:
        parts = line.split()
        if len(parts) < 2 or 'r' not in parts[1]:
            continue
        a, b = parts[0].split('-')
        regions.append((int(a, 16), int(b, 16), parts[-1] if len(parts) > 5 else ''))

total = 0
for start, end, name in regions:
    if name.startswith('[') and name not in ('[heap]', '[stack]'):
        continue
    size = end - start
    if size > 512 << 20:
        continue
    try:
        with open(f'/proc/{pid}/mem', 'rb', 0) as m:
            m.seek(start)
            data = m.read(size)
    except Exception:
        continue
    total += len(data)
    for n in needles:
        idx = data.find(n)
        while idx != -1:
            seg = data[max(0, idx - 60): idx + 120]
            for s in pat.findall(seg):
                if n[:8] in s:
                    hits[s.decode('utf-8', 'replace')] = name
            idx = data.find(n, idx + 1)

print(f'scanned {total/1048576:.0f}MB, unique hits: {len(hits)}')
for k in list(hits)[:25]:
    print(f'  [{hits[k]}] {k}')
