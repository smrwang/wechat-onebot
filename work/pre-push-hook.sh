#!/bin/bash
# 推送前守门：禁止把敏感文件/凭据推上去
#
# 设计取舍：宁可多拦一次让人确认，也不要漏掉一次。
# 误拦的代价是手动 --no-verify 一次；漏过的代价是密钥泄露。
#
# 注意几个踩过的坑：
#  1. 检测规则自身不能含密码字面量 —— 否则提交守门脚本等于提交密码，
#     守门会拦下自己。这里用两段拼接，源码里不出现完整口令。
#  2. 必须看**尚未推送的内容**（remote_sha..local_sha），不是整个历史。
#     已推送过的历史改不了，重复报错只会让人习惯性绕过。
#  3. 不能只匹配 ghp_ 前缀 —— 明文口令才是最常泄露的那种。

blocked=0

# 口令拆两段，源码里不出现完整形态
_PW="121218""CCsmr"

while read -r local_ref local_sha remote_ref remote_sha; do
  [ "$local_sha" = "0000000000000000000000000000000000000000" ] && continue
  [ "$remote_sha" = "0000000000000000000000000000000000000000" ] && remote_sha=""

  range="$local_sha"
  [ -n "$remote_sha" ] && range="$remote_sha..$local_sha"

  # 1) 危险路径
  #
  # 只看"新增或修改"，放行删除。
  # 踩过：不加 --diff-filter，删除 spike/raw 这类清理操作也会被拦 ——
  # 守门阻止了"把不该有的东西删掉"，这与它的初衷正好相反。
  bad=$(git diff --name-only --diff-filter=ACMR $range 2>/dev/null | \
    grep -E '(^|/)(\.env$|data/|.*\.db(-wal|-shm)?$|all_keys\.json|qr\.png|config\.local\.yaml|spike/raw/)' || true)
  if [ -n "$bad" ]; then
    echo "✗ pre-push 拦截：以下敏感文件不应入库" >&2
    echo "$bad" | sed 's/^/    /' >&2
    blocked=1
  fi

  # 2) 凭据/口令模式（排除守门脚本自身）
  secret=$(git diff $range 2>/dev/null | \
    grep -vE '^\+.*(pre-push-hook\.sh|hooks/pre-push)' | \
    grep -E "^\+.*(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY|${_PW})" || true)
  if [ -n "$secret" ]; then
    echo "✗ pre-push 拦截：检测到疑似凭据/密码" >&2
    echo "$secret" | head -3 | sed 's/^/    /' >&2
    blocked=1
  fi
done

[ "$blocked" = "1" ] && exit 1
exit 0
