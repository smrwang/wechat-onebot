#!/bin/bash
# 推送前守门：禁止把敏感文件推上去
# 这不是防我自己，是防"某次 git add -A 顺手带上了不该带的"
blocked=0
while read -r local_ref local_sha remote_ref remote_sha; do
  [ "$local_sha" = "0000000000000000000000000000000000000000" ] && continue
  # 检查待推送范围里的危险路径
  bad=$(git diff --name-only "$remote_sha" "$local_sha" 2>/dev/null | \
    grep -E '(^|/)(\.env$|data/|.*\.db(-wal|-shm)?$|all_keys\.json|qr\.png|config\.local\.yaml|key_info\.db|spike/raw/)' || true)
  if [ -n "$bad" ]; then
    echo "✗ pre-push 拦截：以下敏感文件不应入库" >&2
    echo "$bad" | sed 's/^/    /' >&2
    blocked=1
  fi
  # 检查待推送内容里是否出现真实凭据模式
  # 注意：只匹配"新增行里出现凭据本身"，不做上下文判断。
  # 宁可多拦一次人工确认，也不要漏掉一次。
  secret=$(git diff "$remote_sha" "$local_sha" 2>/dev/null | \
    grep -E '^\+.*(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY|121218""CCsmr)' || true)
  if [ -n "$secret" ]; then
    echo "✗ pre-push 拦截：检测到疑似凭据/密码" >&2
    echo "$secret" | head -3 | sed 's/^/    /' >&2
    blocked=1
  fi
done
[ "$blocked" = "1" ] && exit 1
exit 0
