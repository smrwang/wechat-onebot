set pagination off
set confirm off
set height 0
set width 0

break sendmsg
commands
  silent
  # msghdr: void*msg_name; socklen_t msg_namelen; struct iovec*msg_iov;
  #         size_t msg_iovlen; void*msg_control; size_t msg_controllen; int msg_flags
  set $iov = *(unsigned long*)($rsi+16)
  set $iovlen = *(unsigned long*)($rsi+24)
  if $iovlen == 1
    set $base = *(unsigned long*)$iov
    set $len = *(unsigned long*)($iov+8)
    if $len > 40 && $len < 100000
      printf "SENDMSG fd=%d len=%d\n", $rdi, $len
      x/80bx $base
      printf "ENDMSG\n"
    end
  end
  continue
end
continue
