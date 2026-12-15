"""A webhook catcher for scripts/e2e.sh: keeps every POSTed body and
returns them, one per line, from GET /_list.

    python3 -I scripts/fakehook.py <port>
"""

import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

BODIES = []
LOCK = threading.Lock()


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n)
        with LOCK:
            BODIES.append(body.replace(b"\n", b" "))
        self.send_response(204)
        self.end_headers()

    def do_GET(self):
        with LOCK:
            out = b"\n".join(BODIES) + b"\n"
        self.send_response(200)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        self.wfile.write(out)


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
