"""Bind one localhost port per KIND and answer on it as that server would.

    answering_ports.py PORTS_FILE SECONDS KIND...

KIND is smb, ssh, ftp, http or silent: silent accepts and never says anything,
which is what Docker's proxy does for a server that is not up. The ports go to
PORTS_FILE, in the order named, once all of them are listening.
"""
import os
import socket
import sys
import threading
import time


def answer(conn, kind):
    with conn:
        conn.settimeout(2)
        try:
            if kind == "ssh":
                conn.sendall(b"SSH-2.0-fixture\r\n")
            elif kind == "ftp":
                conn.sendall(b"220 fixture\r\n")
            elif kind == "http" and conn.recv(512):
                conn.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
            elif kind == "smb":
                # Only a whole SMB2 negotiate request is answered: its length
                # says how much follows, and the command is at offset 12.
                head = conn.recv(4, socket.MSG_WAITALL)
                body = conn.recv(int.from_bytes(head[1:4], "big"), socket.MSG_WAITALL)
                if body[:4] == b"\xfeSMB" and body[12:14] == b"\0\0":
                    reply = b"\xfeSMB\x40\0" + b"\0" * 122
                    conn.sendall(len(reply).to_bytes(4, "big") + reply)
            if kind == "silent":
                time.sleep(5)
            else:
                conn.recv(1)
        except OSError:
            pass


def serve(listener, kind):
    while True:
        conn, _ = listener.accept()
        threading.Thread(target=answer, args=(conn, kind), daemon=True).start()


ports = []
for kind in sys.argv[3:]:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    s.listen(64)
    ports.append(str(s.getsockname()[1]))
    threading.Thread(target=serve, args=(s, kind), daemon=True).start()
with open(sys.argv[1] + ".tmp", "w") as f:
    f.write(" ".join(ports))
os.rename(sys.argv[1] + ".tmp", sys.argv[1])
time.sleep(int(sys.argv[2]))
