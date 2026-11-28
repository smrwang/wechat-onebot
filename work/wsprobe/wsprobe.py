import socket, struct, hashlib, base64, threading, json
def handshake(c):
    req = b""
    while b"\r\n\r\n" not in req:
        d = c.recv(4096)
        if not d: return False
        req += d
    key = ""
    for line in req.decode('utf-8','replace').split("\r\n"):
        if line.lower().startswith("sec-websocket-key:"):
            key = line.split(":",1)[1].strip()
    acc = base64.b64encode(hashlib.sha1((key+"258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
    c.sendall(("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n"
               "Connection: Upgrade\r\nSec-WebSocket-Accept: "+acc+"\r\n\r\n").encode())
    return True
def send_frame(c, payload):
    data = payload.encode(); n = len(data)
    if n < 126: h = struct.pack("!BB", 0x81, n)
    elif n < 65536: h = struct.pack("!BBH", 0x81, 126, n)
    else: h = struct.pack("!BBQ", 0x81, 127, n)
    c.sendall(h + data)
def recv_exact(c, n):
    b = b""
    while len(b) < n:
        d = c.recv(n - len(b))
        if not d: return None
        b += d
    return b
def recv_frame(c):
    h = recv_exact(c, 2)
    if not h: return None
    op = h[0] & 0x0F; masked = h[1] & 0x80; n = h[1] & 0x7F
    if n == 126: n = struct.unpack("!H", recv_exact(c,2))[0]
    elif n == 127: n = struct.unpack("!Q", recv_exact(c,8))[0]
    mask = recv_exact(c,4) if masked else None
    data = recv_exact(c, n) if n else b""
    if data is None: return None
    if mask: data = bytes(b ^ mask[i%4] for i,b in enumerate(data))
    return op, data
srv = socket.socket(); srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
srv.bind(('0.0.0.0', 8099)); srv.listen(5)
print("listening 8099", flush=True)
def handle(c, n):
    try:
        if not handshake(c): return
        print(f"[连接#{n}] 握手完成", flush=True)
        send_frame(c, '{"action":"get_login_info","echo":"probe"}')
        hb = 0
        while True:
            c.settimeout(180)
            r = recv_frame(c)
            if r is None: break
            op, data = r
            if op == 8: break
            if op == 9:
                c.sendall(struct.pack("!BB", 0x8A, len(data)) + data); continue
            try: j = json.loads(data.decode())
            except Exception:
                print(f"[连接#{n}] 非JSON {data[:80]!r}", flush=True); continue
            pt = j.get('post_type')
            if pt == 'meta_event':
                hb += 1
                print(f"[连接#{n}] 心跳#{hb} self_id={j.get('self_id')} "
                      f"interval={j.get('interval')} status={j.get('status',{}).get('online')}", flush=True)
            elif pt == 'message':
                print(f"[连接#{n}] 消息 {j.get('message_type')} "
                      f"来自={j.get('sender',{}).get('nickname')} "
                      f"内容={str(j.get('raw_message'))[:60]!r}", flush=True)
            else:
                print(f"[连接#{n}] {json.dumps(j, ensure_ascii=False)[:150]}", flush=True)
    except Exception as e:
        print(f"[连接#{n}] {type(e).__name__}: {e}", flush=True)
    finally:
        print(f"[连接#{n}] 断开", flush=True); c.close()
n = 0
while True:
    c, a = srv.accept(); n += 1
    threading.Thread(target=handle, args=(c,n), daemon=True).start()
