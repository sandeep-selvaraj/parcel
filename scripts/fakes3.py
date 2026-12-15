"""A tiny in-memory S3 stand-in for scripts/e2e.sh: PUT, GET and DELETE of
objects (path-style), rejecting requests that aren't SigV4-signed.
Signatures aren't verified here; internal/s3 checks them against AWS's
published examples.

    python3 -I scripts/fakes3.py <port>
"""

import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

OBJECTS = {}
LOCK = threading.Lock()


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def deny(self):
        auth = self.headers.get("Authorization", "")
        if not auth.startswith("AWS4-HMAC-SHA256 Credential=e2e-key/") or not self.headers.get("X-Amz-Content-Sha256"):
            self.send_response(403)
            self.end_headers()
            self.wfile.write(b"<Error><Code>AccessDenied</Code><Message>bad auth</Message></Error>")
            return True
        return False

    def do_PUT(self):
        if self.deny():
            return
        n = int(self.headers.get("Content-Length") or 0)
        with LOCK:
            OBJECTS[self.path] = self.rfile.read(n)
        self.send_response(200)
        self.end_headers()

    def do_GET(self):
        if self.path == "/_list":  # test helper, unsigned
            with LOCK:
                body = "\n".join(sorted(OBJECTS)).encode()
            self.send_response(200)
            self.end_headers()
            self.wfile.write(body)
            return
        if self.deny():
            return
        with LOCK:
            data = OBJECTS.get(self.path)
        if data is None:
            self.send_response(404)
            self.end_headers()
            self.wfile.write(b"<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>")
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_DELETE(self):
        if self.deny():
            return
        with LOCK:
            OBJECTS.pop(self.path, None)
        self.send_response(204)
        self.end_headers()


ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
