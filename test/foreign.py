# For the e2e check: a registry that nobody should trust. Port 5443 shows a certificate of another authority, port 5080
# speaks plain http only. Both ask for a login and print who connected and who sent one over which way, never the login itself.
import socket, socketserver, ssl, threading
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("/tmp/cert.pem", "/tmp/key.pem")

class Registry(socketserver.BaseRequestHandler):
    def handle(self):
        port, conn = self.server.server_address[1], self.request
        print("connected", port, flush=True)  # before the handshake, which a client with other authorities ends
        conn.settimeout(10)
        try:
            if conn.recv(1, socket.MSG_PEEK) == b"\x16":  # the start of TLS
                if port != 5443:
                    # An https client has to read this as an answer over plain http: that is what makes one fall back.
                    conn.sendall(b"HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
                    conn.shutdown(socket.SHUT_WR)
                    while conn.recv(4096):
                        pass
                    return
                conn = context.wrap_socket(conn, server_side=True)
            way = "tls" if isinstance(conn, ssl.SSLSocket) else "http"
            lines = conn.makefile("rb")
            if not lines.readline():
                return
            headers = []
            while (line := lines.readline()) not in (b"", b"\r\n"):
                headers.append(line.lower())
            print("login" if any(h.startswith(b"authorization:") for h in headers) else "anonymous", port, way, flush=True)
            conn.sendall(b'HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm="e2e"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n')
            conn.shutdown(socket.SHUT_WR)
        except OSError:
            pass

class Server(socketserver.ThreadingTCPServer):
    daemon_threads = allow_reuse_address = True

servers = [Server(("", port), Registry) for port in (5443, 5080)]
for server in servers[1:]:
    threading.Thread(target=server.serve_forever, daemon=True).start()
servers[0].serve_forever()
