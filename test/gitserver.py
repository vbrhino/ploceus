# For the e2e check: serves <folder>/<name>.git over smart HTTP on <port>, read only. A repository with a file
# <name>.token next to it, or next to this script, asks for that password. A file <organisation>.org next to this script
# names repositories: they are listed as public ones of that organisation, like at api.github.com, and served as
# /<organisation>/<name>, like at github.com.
import base64, http.server, json, os, re, subprocess, sys
here = os.path.dirname(os.path.abspath(__file__))
class H(http.server.BaseHTTPRequestHandler):
    def repo(self):
        m = re.fullmatch(r"(?:/([a-z0-9-]+)\.git|/[A-Za-z0-9-]+/([a-z0-9-]+))/(info/refs\?service=git-upload-pack|git-upload-pack)", self.path)
        name = m and (m[1] or m[2])
        if not m or not os.path.isdir(f"{sys.argv[1]}/{name}.git"): self.send_error(404); return None
        token = next((t for t in (f"{sys.argv[1]}/{name}.token", f"{here}/{name}.token") if os.path.exists(t)), None)
        if token:
            given = base64.b64decode(self.headers.get("Authorization", "").removeprefix("Basic ")).decode().partition(":")[2]
            if given != open(token).read().strip():
                self.send_response(401); self.send_header("WWW-Authenticate", "Basic"); self.send_header("Content-Length", "0"); self.end_headers(); return None
        return f"{sys.argv[1]}/{name}.git"
    def answer(self, kind, body):
        self.send_response(200); self.send_header("Content-Type", f"application/x-git-upload-pack-{kind}"); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def pack(self, *args, data=b""):
        env = {**os.environ, "GIT_PROTOCOL": self.headers.get("Git-Protocol", "")}
        return subprocess.run(["git", "-c", "safe.directory=*", "-c", "uploadpack.allowAnySHA1InWant=true", "upload-pack", "--stateless-rpc", *args], input=data, stdout=subprocess.PIPE, env=env).stdout
    def organisation(self, name):
        if not os.path.exists(f"{here}/{name}.org"): self.send_error(404); return
        public = {"private": False, "visibility": "public", "owner": {"login": name}, "default_branch": "main"}
        body = json.dumps([{"name": repo, **public} for repo in open(f"{here}/{name}.org").read().split()]).encode()
        self.send_response(200); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def do_GET(self):
        if m := re.fullmatch(r"/orgs/([A-Za-z0-9-]+)/repos\?.*", self.path): return self.organisation(m[1])
        if repo := self.repo(): self.answer("advertisement", b"001e# service=git-upload-pack\n0000" + self.pack("--advertise-refs", repo))
    def do_POST(self):
        data = self.rfile.read(int(self.headers["Content-Length"]))
        if repo := self.repo(): self.answer("result", self.pack(repo, data=data))
http.server.ThreadingHTTPServer(("", int(sys.argv[2])), H).serve_forever()
