#!/bin/bash
# 克隆仓库后跑一次：安装 pre-push 守门
# .git/hooks 不入库（git 的设计），所以用脚本复制
cd "$(dirname "$0")/.." || exit 1
cp work/pre-push-hook.sh .git/hooks/pre-push
chmod +x .git/hooks/pre-push
echo "已安装 .git/hooks/pre-push"
