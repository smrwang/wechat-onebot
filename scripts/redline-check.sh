#!/usr/bin/env bash
# 红线检查：代码/配置/镜像定义中不得出现任何图像管线（截屏 / OCR / 坐标点击 / CV）
#
# 三个已知坑（都踩过，写在这里防回退）：
#  1. 短词必须加 \b 词边界：否则 base64 哈希里的随机 "RDp" 会误报成 rdp；
#  2. 不要同时用 --include 和 --exclude：GNU grep 里两者混用时 --include 会失效，
#     .md 会被当成代码扫进去 → 改为只用 --include，命中行再用 grep -v 过滤 vendored 路径；
#  3. node_modules / .qrnode 是第三方依赖（它们的 package.json 里就有 "screenshot" 字样），不是我们的代码。
set -uo pipefail
cd "$(dirname "$0")/.."

PAT='\bvnc\b|\brdp\b|x11grab|tesseract|screenshot|pyautogui|opencv|\bcv2\b|template.?match|XGetImage|XShmGetImage|xdotool|\bscrot\b|\bmaim\b|import -window|截屏|屏幕抓取|图像识别|坐标点击'

CODE_INC=(--include='*.go' --include='*.c' --include='*.h' --include='*.py' --include='*.js'
          --include='*.sh' --include='*.yml' --include='*.yaml' --include='*.toml'
          --include='Dockerfile' --include='*.dockerfile' --include='*.json')
VENDOR='/(node_modules|\.qrnode|__pycache__|\.git|raw)/|(package|package-lock)\.json'

echo "== 1) 代码/配置/镜像定义（排除 vendored 依赖）=="
hits=$(grep -rniE "$PAT" "${CODE_INC[@]}" . 2>/dev/null \
       | grep -vE "$VENDOR" \
       | grep -v '^./scripts/redline-check.sh')
if [ -n "$hits" ]; then
  echo "$hits"
  echo "!! REDLINE VIOLATION：代码或配置里出现了图像管线依赖"
  exit 1
fi
echo "   clean"

echo "== 2) 文档提及（人工确认仅用于\"禁止说明\"）=="
if grep -rniE "$PAT" --include='*.md' . 2>/dev/null | grep -vE "$VENDOR" | head -20; then
  echo "   以上为文档中的禁止性说明，非实现"
else
  echo "   none"
fi

echo "== 3) 运行时进程检查（部署后跑）=="
echo '   ps -eo comm | grep -Ei "xvfb|xorg|tesseract|vnc"   # 仅 Xvfb 可接受'

echo "OK"
