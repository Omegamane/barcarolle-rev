"""Phase 3 logging server: see what the patched client sends.

    PYTHONPATH=.pydeps python3 tools/logserver.py [--port 8080] [--log-dir logs]

Logs every request (method, path, query, headers, body) as one JSONL record in
<log-dir>/requests-<date>.jsonl and a short summary on stdout. Form `d`/`h` payloads
(POST body, or the query string of GET MasterDataDownload) are decoded with
tools/apicodec.py using the built-in token; on failure the raw body is kept.

Responses:
  POST /api/GameStartup  -> X-Error-Code: 0, sealed {ipAddress: <client ip>, token: <echoed token>}
  any other /api/...     -> X-Error-Code: --error-code (default 13000 DbConnectFailed), empty body
  anything else          -> 404
"""
import argparse
import datetime
import json
import os
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import apicodec  # noqa: E402

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
_lock = threading.Lock()


def jsonable(o):
    if isinstance(o, (bytes, bytearray)):
        return {"$bin": bytes(o).hex()}
    if isinstance(o, dict):
        return {str(k): jsonable(v) for k, v in o.items()}
    if isinstance(o, (list, tuple)):
        return [jsonable(v) for v in o]
    return o


def try_decode(fields):
    """fields: dict from parse_qs. Returns a decode record or None if no d/h present."""
    if "d" not in fields or "h" not in fields:
        return None
    d, h = fields["d"][0], fields["h"][0]
    rec = {"token": "default"}
    try:
        rec["data"] = apicodec.open_(d, h, apicodec.DEFAULT_TOKEN)
        rec["ok"] = True
    except Exception as e:  # wrong token, bad hash, not msgpack...
        rec["ok"] = False
        rec["error"] = f"{type(e).__name__}: {e}"
    return rec


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "barcarolle-logserver/0.1"

    def log_message(self, fmt, *args):  # replaced by our own logging
        pass

    def _handle(self):
        t0 = time.time()
        url = urllib.parse.urlsplit(self.path)
        query = urllib.parse.parse_qs(url.query, keep_blank_values=True)
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n) if n else b""
        rec = {
            "ts": datetime.datetime.now().isoformat(timespec="milliseconds"),
            "client": self.client_address[0],
            "method": self.command,
            "path": url.path,
            "query": {k: v if len(v) > 1 else v[0] for k, v in query.items()},
            "headers": dict(self.headers.items()),
            "body_len": len(body),
        }
        decoded = try_decode(query)
        if body:
            try:
                text = body.decode("ascii")
                form = urllib.parse.parse_qs(text, keep_blank_values=True)
            except UnicodeDecodeError:
                text, form = None, {}
            decoded = try_decode(form) or decoded
            if not (decoded and decoded.get("ok")):
                rec["body"] = text if text is not None else {"$bin": body.hex()}
        if decoded:
            rec["decoded"] = decoded

        status, headers, out, resp_obj = self._route(url.path, decoded)
        rec["response"] = {"status": status, "headers": headers}
        if resp_obj is not None:
            rec["response"]["data"] = resp_obj

        self.send_response(status)
        for k, v in headers.items():
            self.send_header(k, v)
        self.send_header("Content-Length", str(len(out)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(out)
        rec["ms"] = round((time.time() - t0) * 1000, 1)
        self.server.write_record(rec)

    def _route(self, path, decoded):
        now = str(int(time.time()))
        req = decoded["data"] if decoded and decoded.get("ok") and isinstance(decoded["data"], dict) else {}
        if path == "/api/GameStartup":
            # extractGameStartupApiResponseContents (0xB0D430) reads top-level ipAddress and token.
            obj = {"ipAddress": self.client_address[0], "token": req.get("token", "")}
            d, h = apicodec.seal(obj, apicodec.DEFAULT_TOKEN)
            return 200, {"Content-Type": "text/plain", "X-Error-Code": "0", "X-Server-Time": now}, \
                f"d={d}&h={h}".encode("ascii"), obj
        if path.startswith("/api/"):
            return 200, {"Content-Type": "text/plain", "X-Error-Code": str(self.server.error_code),
                         "X-Server-Time": now}, b"", None
        return 404, {"Content-Type": "text/plain"}, b"not found\n", None

    do_GET = do_POST = do_PUT = do_HEAD = do_DELETE = do_OPTIONS = _handle


class Server(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, addr, log_dir, error_code):
        super().__init__(addr, Handler)
        self.log_dir, self.error_code = log_dir, error_code
        os.makedirs(log_dir, exist_ok=True)

    def write_record(self, rec):
        path = os.path.join(self.log_dir, f"requests-{rec['ts'][:10]}.jsonl")
        line = json.dumps(jsonable(rec), ensure_ascii=False)
        dec = rec.get("decoded")
        summary = f"{rec['ts'][11:]} {rec['client']} {rec['method']} {rec['path']} -> " \
                  f"{rec['response']['status']} X-Error-Code={rec['response']['headers'].get('X-Error-Code', '-')}"
        with _lock:
            with open(path, "a", encoding="utf-8") as f:
                f.write(line + "\n")
            print(summary, flush=True)
            if dec:
                shown = jsonable(dec["data"]) if dec.get("ok") else dec["error"]
                print("    request:", json.dumps(shown, ensure_ascii=False)[:2000], flush=True)
            elif rec.get("body"):
                print("    raw body:", str(rec["body"])[:300], flush=True)
            if "data" in rec["response"]:
                print("    response:", json.dumps(jsonable(rec["response"]["data"]), ensure_ascii=False), flush=True)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--host", default="0.0.0.0")
    ap.add_argument("--port", type=int, default=8080)
    ap.add_argument("--log-dir", default=os.path.join(REPO, "logs"))
    ap.add_argument("--error-code", type=int, default=13000,
                    help="X-Error-Code for unimplemented /api routes (13000 = DbConnectFailed)")
    a = ap.parse_args()
    srv = Server((a.host, a.port), a.log_dir, a.error_code)
    print(f"listening on {a.host}:{a.port}, logging to {a.log_dir}", flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
