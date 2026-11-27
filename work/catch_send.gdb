set pagination off
set confirm off
set height 0
set width 0
set print pretty off

# libmmmojo.so 基址 0x7baed0c00000 + SendMMMojoWriteInfo 偏移 0x3e940
set $send = 0x7baed0c3e940

break *$send
commands
  silent
  printf "===CALL===\n"
  printf "rdi=%p rsi=%p rdx=%p rcx=%p r8=%p\n", $rdi, $rsi, $rdx, $rcx, $r8
  if $rdi != 0
    printf "--info dump (0x120)--\n"
    x/36gx $rdi
    printf "--info as bytes--\n"
    x/288bx $rdi
  end
  continue
end
continue
