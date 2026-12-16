"""Serve the upstream Jev Q4 scorer on loopback for the Catalyst replay."""

import argparse
import json
import sys
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

class Handler(BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        pass

    def reply(self, status, response):
        wire = json.dumps(response, allow_nan=False).encode('utf-8')
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(wire)))
        self.end_headers()
        try:
            self.wfile.write(wire)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        if self.path != '/health':
            self.reply(404, {'error': 'unknown path'})
            return
        self.reply(200, self.server.readiness)

    def do_POST(self):
        if self.path != '/v1/score':
            self.reply(404, {'error': 'unknown path'})
            return
        started = time.perf_counter()
        try:
            length = int(self.headers.get('Content-Length', '0'))
            if not 0 < length <= 131072:
                self.reply(413, {'error': 'request must contain 1 to 131072 bytes'})
                return
            request = json.loads(self.rfile.read(length))
            state = request['state']
            question = request['question']
            options = request['options']
            if not isinstance(state, (str, dict)) or not isinstance(question, str) or not isinstance(options, (dict, list)):
                raise ValueError('expected state, question and options')
        except (ValueError, TypeError, KeyError):
            self.reply(400, {'error': 'invalid scoring request'})
            return
        try:
            result = self.server.engine.decide(state, question, options)
        except (ValueError, TypeError):
            self.reply(400, {'error': 'invalid or oversized model input'})
            return
        except (RuntimeError, OSError, FloatingPointError):
            self.reply(503, {'error': 'scorer unavailable'})
            return
        result['duration_ms'] = (time.perf_counter() - started) * 1000
        self.reply(200, result)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--bundle', type=Path, required=True,
                        help='upstream GGUF bundle with the Python wrapper and model artifacts')
    parser.add_argument('--port', type=int, default=17873)
    parser.add_argument('--gpu-layers', type=int, default=999)
    parser.add_argument('--scorer', type=Path, required=True,
                        help='compiled upstream scorer executable')
    args = parser.parse_args()
    sys.path.insert(0, str(args.bundle.resolve()))
    from jev_style_decision_gguf import JevStyleDecisionGGUF

    started = time.perf_counter()
    engine = JevStyleDecisionGGUF(args.bundle.resolve(), quant='Q4_K_M', binary=args.scorer.resolve(),
                                  n_gpu_layers=args.gpu_layers, stderr=sys.stderr)
    try:
        with HTTPServer(('127.0.0.1', args.port), Handler) as server:
            server.engine = engine
            server.readiness = {**engine.info, 'gpu_layers_requested': args.gpu_layers,
                                'ready_ms': (time.perf_counter() - started) * 1000,
                                'scorer_pid': engine.proc.pid}
            print(json.dumps(server.readiness), flush=True)
            server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        engine.close()


if __name__ == '__main__':
    main()
