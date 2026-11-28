#!/bin/bash
# 全量 API 回归：标准 OneBot v11 + 微信扩展
T="Authorization: Bearer $(grep WXOB_TOKEN docker/.env|cut -d= -f2)"
B="http://127.0.0.1:5701"
PASS=0; FAIL=0; FAILED=""
chk() { # chk 名称 url 期望retcode
  local rc
  rc=$(curl -s -m 8 -H "$T" "$B/$2" 2>/dev/null | python3 -c "import json,sys;print(json.load(sys.stdin).get('retcode','PARSE_ERR'))" 2>/dev/null || echo "CONN_ERR")
  if [ "$rc" = "$3" ]; then PASS=$((PASS+1)); printf "  ✓ %-34s rc=%s\n" "$1" "$rc"
  else FAIL=$((FAIL+1)); FAILED="$FAILED\n  ✗ $1 rc=$rc 期望 $3"; printf "  ✗ %-34s rc=%s (期望 %s)\n" "$1" "$rc" "$3"; fi
}
echo "=== 标准 OneBot v11 ==="
chk get_login_info get_login_info 0
chk get_status get_status 0
chk get_version_info get_version_info 0
chk get_friend_list get_friend_list 0
chk get_group_list get_group_list 0
chk get_group_member_list get_group_member_list?group_id=1174900261457983467 0
chk get_stranger_info get_stranger_info?user_id=4297537176512703684 0
chk get_group_msg_history get_group_msg_history?group_id=1174900261457983467 0
chk get_friend_msg_history get_friend_msg_history?user_id=4297537176512703684 0
# 动态取一条真实消息 ID：写死的话消息一旦被内存覆盖就会假失败
GID=1174900261457983467
MID=$(curl -s -m 8 -H "$T" "$B/get_group_msg_history?group_id=$GID&count=1" 2>/dev/null | python3 -c "
import json,sys
try:
    d=json.load(sys.stdin)['data']
    print(d[0]['message_id'] if d else '')
except Exception: print('')" 2>/dev/null)
if [ -n "$MID" ]; then chk get_msg "get_msg?message_id=$MID" 0; else echo "  - get_msg 跳过（无可用消息 ID）"; fi
chk get_recent_contact get_recent_contact 102
echo "=== 无能力（应 1404）==="
chk send_like send_like?user_id=1\&times=1 1404
chk get_cookies get_cookies 1404
chk get_csrf_token get_csrf_token 1404
chk get_online_clients get_online_clients 102
echo "=== 参数错误（应 100）==="
chk get_stranger_info-缺参 get_stranger_info 100
chk get_group_msg_history-缺参 get_group_msg_history 100
echo "=== 微信扩展 ==="
chk wechat_get_client_status wechat_get_client_status 0
chk wechat_get_chat_history wechat_get_chat_history?chat_id=2540299903568569125 0
chk wechat_get_contact_profile wechat_get_contact_profile?user_id=4297537176512703684 0
echo "=== 负 offset 不崩（H-5）==="
chk wechat_chat_history-负数 wechat_get_chat_history?chat_id=2540299903568569125\&offset=-1 0
echo ""
echo "通过 $PASS / 失败 $FAIL"
[ -n "$FAILED" ] && echo -e "失败项:$FAILED"
