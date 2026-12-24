# For the e2e check: serves <folder>/<name>.git over smart HTTP on <port>, read only. A repository with a file
# <name>.token next to it asks for that password.
import base64, http.server, os, re, subprocess, sys
class H(http.server.BaseHTTPRequestHandler):
    def repo(self):
        m = re.fullmatch(r"/([a-z0-9-]+)\.git/(info/refs\?service=git-upload-pack|git-upload-pack)", self.path)
        if not m or not os.path.isdir(f"{sys.argv[1]}/{m[1]}.git"): self.send_error(404); return None
        token = f"{sys.argv[1]}/{m[1]}.token"
        if os.path.exists(token):
            given = base64.b64decode(self.headers.get("Authorization", "").removeprefix("Basic ")).decode().partition(":")[2]
            if given != open(token).read().strip():
                self.send_response(401); self.send_header("WWW-Authenticate", "Basic"); self.send_header("Content-Length", "0"); self.end_headers(); return None
        return f"{sys.argv[1]}/{m[1]}.git"
    def answer(self, kind, body):
        self.send_response(200); self.send_header("Content-Type", f"application/x-git-upload-pack-{kind}"); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def pack(self, *args, data=b""):
        env = {**os.environ, "GIT_PROTOCOL": self.headers.get("Git-Protocol", "")}
        return subprocess.run(["git", "-c", "safe.directory=*", "-c", "uploadpack.allowAnySHA1InWant=true", "upload-pack", "--stateless-rpc", *args], input=data, stdout=subprocess.PIPE, env=env).stdout
    def do_GET(self):
        if repo := self.repo(): self.answer("advertisement", b"001e# service=git-upload-pack\n0000" + self.pack("--advertise-refs", repo))
    def do_POST(self):
        data = self.rfile.read(int(self.headers["Content-Length"]))
        if repo := self.repo(): self.answer("result", self.pack(repo, data=data))
http.server.ThreadingHTTPServer(("", int(sys.argv[2])), H).serve_forever()
