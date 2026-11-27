set pagination off
set confirm off
set height 0
set width 0
set breakpoint pending on

# 捕获 write 到 socket/pipe 的调用，过滤含 test-2 的缓冲区
break write
commands
  silent
  if $rdx > 4 && $rdx < 65536
    set $buf = (char*)$rsi
    set $n = (int)$rdx
    # 只看前 64 字节里是否有可打印内容
    printf "WRITE fd=%d len=%d\n", $rdi, $rdx
    x/32bx $rsi
  end
  continue
end
continue
