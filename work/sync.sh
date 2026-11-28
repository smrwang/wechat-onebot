#!/bin/bash
# 每个流程收尾时调用：质量门禁 → 提交 → 推送
#
#   用法: work/sync.sh "提交说明"
#
# 设计意图：把"改完了"和"推上去了"合成一个动作。
# 之前两次 push 超时是因为 git 在等用户名输入，
# 已在全局配了 HTTP/1.1 + credential.helper store，不再卡。
set -e
cd "$(dirname "$0")/.."
MSG="${1:?用法: work/sync.sh \"提交说明\"}"

export PATH=$HOME/tools/go/bin:$PATH
export GIT_TERMINAL_PROMPT=0

# 1) 质量门禁：不过就不提交
if [ -n "$(gofmt -l . 2>/dev/null)" ]; then
  echo "✗ gofmt 不干净："; gofmt -l .; exit 1
fi
if [ -n "$(go vet ./... 2>&1)" ]; then
  echo "✗ go vet 有告警："; go vet ./...; exit 1
fi
if ! CGO_ENABLED=1 go test ./... -count=1 2>&1 | grep -q "^ok"; then
  echo "✗ 测试未通过"; CGO_ENABLED=1 go test ./... -count=1; exit 1
fi

# 2) 提交（无改动就跳过）
if [ -z "$(git status --porcelain)" ]; then
  echo "· 工作树干净，无需提交"
else
  git add -A
  git -c user.name="wechat-onebot" -c user.email="dev@localhost" commit -q -m "$MSG"
  echo "· 已提交 $(git log --oneline -1)"
fi

# 3) 推送（带重试：这台机器到 GitHub 偶尔 TLS 中断）
for i in 1 2 3; do
  if timeout 180 git push origin master 2>&1 | tee /tmp/sync_push.log | grep -qE "master -> master|Everything up-to-date"; then
    echo "· 已推送 origin/master"
    exit 0
  fi
  echo "· 第 $i 次推送失败，10s 后重试"
  sleep 10
done
echo "✗ 推送三次均失败，见 /tmp/sync_push.log"
exit 1
