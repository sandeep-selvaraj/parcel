"""A tiny stand-in for the GitHub REST API, used by scripts/e2e.sh.

Serves exactly what Parcel's GitHub App integration calls: installation
tokens, repository tarballs, commit statuses and issue comments. Every
request is appended to <dir>/calls.log (one JSON object per line) and the
current PR comments are written to <dir>/comments.json.

    python3 -I scripts/fakegithub.py <dir> [port]
"""

import io
import json
import os
import sys
import tarfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

OUT = sys.argv[1]
PORT = int(sys.argv[2]) if len(sys.argv) > 2 else 7999
LOCK = threading.Lock()
COMMENTS = {}  # id -> body

FILES = {
    "Dockerfile": 'FROM node:22-alpine\nWORKDIR /app\nCOPY server.js .\nCMD ["node", "server.js"]\n',
    "server.js": 'require("http").createServer((q, r) => r.end("from github " + process.env.PARCEL_ENV + "\\n"))'
    '.listen(process.env.PORT || 3000, "0.0.0.0");\n',
}


def tarball(sha):
    """A gzipped tarball with one top-level directory, like GitHub's."""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tar:
        for name, content in FILES.items():
            data = content.encode()
            info = tarfile.TarInfo(f"acme-hello-{sha[:7]}/{name}")
            info.size = len(data)
            info.mode = 0o644
            tar.addfile(info, io.BytesIO(data))
    return buf.getvalue()


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def record(self, body=None):
        entry = {"m": self.command, "p": self.path, "auth": self.headers.get("Authorization", "")[:10]}
        if isinstance(body, dict):
            entry.update({k: body[k] for k in ("state", "context", "description") if k in body})
        with LOCK, open(os.path.join(OUT, "calls.log"), "a") as f:
            f.write(json.dumps(entry) + "\n")

    def reply(self, code, obj=None, raw=None):
        self.send_response(code)
        self.end_headers()
        if raw is not None:
            self.wfile.write(raw)
        elif obj is not None:
            self.wfile.write(json.dumps(obj).encode())

    def body(self):
        n = int(self.headers.get("Content-Length") or 0)
        return json.loads(self.rfile.read(n) or b"null")

    def authed(self):
        if self.headers.get("Authorization") != "Bearer ghs_fake":
            self.reply(401, {"message": "Bad credentials"})
            return False
        return True

    def save_comments(self):
        with open(os.path.join(OUT, "comments.json"), "w") as f:
            json.dump(COMMENTS, f)

    def do_GET(self):
        self.record()
        path = self.path.split("?")[0]
        if path == "/":
            return self.reply(200, {"fake": "github"})
        if not self.authed():
            return
        if "/tarball/" in path:
            return self.reply(200, raw=tarball(path.rsplit("/", 1)[1]))
        if path.endswith("/comments"):
            with LOCK:
                return self.reply(200, [{"id": k, "body": v} for k, v in COMMENTS.items()])
        self.reply(404, {"message": "Not Found"})

    def do_POST(self):
        body = self.body()
        self.record(body)
        if self.path.endswith("/access_tokens"):
            if not self.headers.get("Authorization", "").startswith("Bearer ey"):
                return self.reply(401, {"message": "A JSON web token is required"})
            return self.reply(201, {"token": "ghs_fake", "expires_at": "2099-01-01T00:00:00Z"})
        if not self.authed():
            return
        if self.path.endswith("/comments"):
            with LOCK:
                COMMENTS[len(COMMENTS) + 1] = body["body"]
                self.save_comments()
            return self.reply(201, {})
        if "/statuses/" in self.path:
            return self.reply(201, {})
        self.reply(404, {"message": "Not Found"})

    def do_PATCH(self):
        body = self.body()
        self.record(body)
        if not self.authed():
            return
        with LOCK:
            COMMENTS[int(self.path.rsplit("/", 1)[1])] = body["body"]
            self.save_comments()
        self.reply(200, {})


os.makedirs(OUT, exist_ok=True)
ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
