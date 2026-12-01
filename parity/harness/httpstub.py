"""HTTPS stub for alerting pings and the upgrade release download.

Listens on 127.0.0.1:443 with a certificate issued by a throwaway CA that
entry.sh adds to the container trust store; /etc/hosts maps hc-ping.com and
github.com to 127.0.0.1. No code seam is needed in backupctl.

Per request it appends {method, host, path, content_type, body} to
/parity-run/http.jsonl. Responses come from /parity-run/http.json, a list
of {"path_regex", "status", "body_file" | "body"}; the first match wins and
the default is 200 with an empty body.
"""
import http.server
import json
import re
import ssl
import sys

RUN = '/parity-run'


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def log_message(self, *_args):
        pass

    def _handle(self):
        length = int(self.headers.get('Content-Length') or 0)
        body = self.rfile.read(length) if length else b''
        record = {
            'method': self.command,
            'host': (self.headers.get('Host') or '').split(':')[0],
            'path': self.path,
            'content_type': self.headers.get('Content-Type'),
            'body': body.decode('utf-8', 'replace'),
        }
        try:
            with open(f'{RUN}/http.jsonl', 'a', encoding='utf-8') as log:
                log.write(json.dumps(record) + '\n')
        except OSError:
            pass
        status, payload = 200, b''
        try:
            with open(f'{RUN}/http.json', encoding='utf-8') as handle:
                rules = json.load(handle)
        except (OSError, ValueError):
            rules = []
        for rule in rules:
            if re.search(rule['path_regex'], self.path):
                status = rule.get('status', 200)
                if 'body_file' in rule:
                    with open(rule['body_file'], 'rb') as handle:
                        payload = handle.read()
                else:
                    payload = rule.get('body', '').encode('utf-8')
                break
        self.send_response(status)
        self.send_header('Content-Length', str(len(payload)))
        self.send_header('Connection', 'close')
        self.end_headers()
        self.wfile.write(payload)

    do_GET = _handle
    do_POST = _handle
    do_HEAD = _handle


def main():
    cert, key = sys.argv[1], sys.argv[2]
    server = http.server.ThreadingHTTPServer(('127.0.0.1', 443), Handler)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert, key)
    server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == '__main__':
    main()
