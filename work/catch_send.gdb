# 抓 SendMMMojoWriteInfo 调用参数（只读观测，不改行为）
# 基址 0x7baed0c00000 + 偏移 0x3e940 = 0x7baed0c3e940
set pagination off
set confirm off
set height 0
set width 0

# 断在 SendMMMojoWriteInfo 入口
break *0x7baed0c3e940
commands
  silent
  printf "\n=== SendMMMojoWriteInfo ===\n"
  printf "  rdi(info*) = %p\n", $rdi
  printf "  rsi        = %p\n", $rsi
  printf "  rdx        = %p\n", $rdx
  # info 结构前 0x120 字节
  x/36gx $rdi
  continue
end
continue
