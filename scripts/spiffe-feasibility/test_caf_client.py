# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Local TLS/HTTP contract tests. No network-device access or real credentials."""

import hashlib
import http.server
import json
from pathlib import Path
import shutil
import ssl
import subprocess
import tempfile
import threading
import unittest
from urllib.parse import parse_qs, urlsplit

from caf_client import CAFClient, CAFError, MAX_APPDATA, PREFIX


class CAFClientTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        openssl = shutil.which("openssl")
        if not openssl:
            raise unittest.SkipTest("openssl is required for local TLS fixtures")
        cls.temp = tempfile.TemporaryDirectory(prefix="cvk-caf-client-test-")
        root = Path(cls.temp.name)
        cls.certificates = {}
        for name, san in (("primary", False), ("other", False), ("san", True)):
            cert, key = root / (name + ".crt"), root / (name + ".key")
            args = [openssl, "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                    "-subj", "/CN=device.example", "-keyout", str(key), "-out", str(cert),
                    "-addext", "basicConstraints=critical,CA:TRUE",
                    "-addext", "keyUsage=critical,digitalSignature,keyCertSign,cRLSign"]
            if san:
                args += ["-addext", "subjectAltName=DNS:device.example"]
            result = subprocess.run(args, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=15)
            if result.returncode:
                raise RuntimeError("could not generate local TLS fixture")
            cls.certificates[name] = (cert, key, hashlib.sha256(ssl.PEM_cert_to_DER_cert(cert.read_text())).hexdigest())

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    def setUp(self):
        self.requests = []
        self.files = {}
        self.directories = {PREFIX + "apps/owned-app/appdata/",
                            PREFIX + "apps/owned-app/appdata/probe/"}
        self.directory_status = 200
        self.redirect = False
        self.fail_upload = False
        self.disconnect_upload = False
        self.reject_read_count = 0
        self.reject_upload = False
        self.auth_count = 0
        self.runtime_query = None
        owner = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def respond(self, status, body=b"", content_type="application/json"):
                self.send_response(status)
                self.send_header("Content-Type", content_type)
                self.send_header("Content-Length", str(len(body)))
                if status == 302:
                    self.send_header("Location", "https://unrelated.invalid/secret")
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                owner.requests.append((self.command, self.path, dict(self.headers), body))
                if self.path == PREFIX + "tokenservice":
                    owner.auth_count += 1
                    token = "fixture-token" if owner.auth_count == 1 else "fixture-token-" + str(owner.auth_count)
                    self.respond(200, json.dumps({"token": {"id": token}}).encode())
                elif "/appdata/" in self.path:
                    if owner.reject_upload:
                        self.respond(401, b"PRIVATE-SERVER-ERROR-DETAILS")
                        return
                    owner.files[self.path] = body
                    if owner.disconnect_upload:
                        self.connection.close()
                        return
                    self.respond(500 if owner.fail_upload else 201, b"PRIVATE-SERVER-ERROR-DETAILS" if owner.fail_upload else b"")
                else:
                    self.respond(404)

            def do_GET(self):
                owner.requests.append((self.command, self.path, dict(self.headers), None))
                if owner.reject_read_count:
                    owner.reject_read_count -= 1
                    self.respond(401, b"PRIVATE-SERVER-ERROR-DETAILS")
                elif owner.redirect:
                    self.respond(302)
                elif self.path.startswith(PREFIX + "platform/runtime_options"):
                    owner.runtime_query = parse_qs(urlsplit(self.path).query)
                    self.respond(200, b'{"supported_options":["cap-drop"]}')
                elif self.path == PREFIX + "platform/capability":
                    self.respond(200, b'{"compute_nodes":[]}')
                elif self.path in owner.files:
                    self.respond(200, owner.files[self.path], "application/octet-stream")
                elif self.path in owner.directories:
                    entries = [{"name": p[len(self.path):], "type": "file", "size": len(data)}
                               for p, data in owner.files.items()
                               if p.startswith(self.path) and "/" not in p[len(self.path):]]
                    self.respond(owner.directory_status, json.dumps(entries).encode())
                else:
                    self.respond(404, b"PRIVATE-SERVER-ERROR-DETAILS")

        class Server(http.server.ThreadingHTTPServer):
            def handle_error(self, *_):
                # Pin-failure tests intentionally close after the TLS handshake.
                pass

        self.server = Server(("127.0.0.1", 0), Handler)
        cert, key, _ = self.certificates["primary"]
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(cert, key)
        self.server.socket = context.wrap_socket(self.server.socket, server_side=True)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=3)

    def client(self, **overrides):
        cert, _, pin = self.certificates["primary"]
        kwargs = dict(trusted_certificate_file=str(cert), leaf_sha256=pin,
                      owned_app_ids=["owned-app"], port=self.server.server_port,
                      legacy_no_san=True, timeout=2)
        kwargs.update(overrides)
        return CAFClient("127.0.0.1", "fixture-user", "fixture-password", **kwargs)

    def assert_code(self, code, call):
        with self.assertRaises(CAFError) as result:
            call()
        self.assertEqual(result.exception.code, code)
        self.assertNotIn("fixture-password", str(result.exception))
        self.assertNotIn("PRIVATE-SERVER", str(result.exception))
        return result.exception

    def test_authentication_and_owned_appdata_roundtrip(self):
        client = self.client()
        self.assertEqual(client.capability(), {"compute_nodes": []})
        client.upload_appdata("owned-app", "probe/delivery.challenge", b"own-fixture\n")
        self.assertEqual(client.get_appdata("owned-app", "probe/delivery.challenge"), b"own-fixture\n")
        self.assertEqual(sum(p == PREFIX + "tokenservice" for _, p, _, _ in self.requests), 1)
        for _, path, headers, _ in self.requests:
            if path == PREFIX + "tokenservice":
                self.assertTrue(headers.get("Authorization", "").startswith("Basic "))
                self.assertNotIn("X-Token-Id", headers)
            else:
                self.assertEqual(headers.get("X-Token-Id"), "fixture-token")
                self.assertNotIn("Authorization", headers)
        upload = [r for r in self.requests if r[0] == "POST" and "/appdata/" in r[1]]
        self.assertEqual(len(upload), 1)
        self.assertEqual(upload[0][3], b"own-fixture\n")
        self.assertEqual(upload[0][2]["Content-Type"], "application/octet-stream")

    def test_exact_leaf_pin_checked_before_any_http_credentials(self):
        self.assert_code("tls_leaf_pin_mismatch", self.client(leaf_sha256="0" * 64).capability)
        self.assertEqual(self.requests, [])

    def test_untrusted_certificate_fails_before_any_http_credentials(self):
        other_cert, _, _ = self.certificates["other"]
        self.assert_code("tls_certificate_verification_failed", self.client(trusted_certificate_file=str(other_cert)).capability)
        self.assertEqual(self.requests, [])

    def test_hostname_validation_is_default_and_exception_is_explicit(self):
        self.assert_code("tls_certificate_verification_failed", self.client(legacy_no_san=False).capability)
        self.assertEqual(self.requests, [])
        self.assertEqual(self.client()._context.verify_mode, ssl.CERT_REQUIRED)

    def test_legacy_exception_rejects_certificate_with_san(self):
        cert, key, pin = self.certificates["san"]
        self.server.socket.context.load_cert_chain(cert, key)
        self.assert_code("legacy_no_san_requires_certificate_without_san",
                         self.client(trusted_certificate_file=str(cert), leaf_sha256=pin).capability)
        self.assertEqual(self.requests, [])

    def test_redirect_is_not_followed(self):
        self.redirect = True
        error = self.assert_code("redirect_rejected", self.client().capability)
        self.assertEqual(error.http_status, 302)
        self.assertEqual(len(self.requests), 2)

    def test_options_plain_and_explicit_ioxclient_quoted_forms(self):
        client = self.client()
        client.runtime_options("--cap-drop=net_admin")
        self.assertEqual(self.runtime_query, {"options": ["--cap-drop=net_admin"]})
        client.runtime_options("--cap-drop net_admin", quote_options=True)
        self.assertEqual(self.runtime_query, {"options": [json.dumps("--cap-drop net_admin")]})

    def test_unowned_paths_traversal_and_large_upload_fail_before_auth(self):
        client = self.client()
        self.assert_code("app_not_owned_by_experiment", lambda: client.get_appdata("another-app", "file"))
        for path in ("", "/file", "../file", "a/../file", "a//file", "a%2fb", "a?x", "a\\b"):
            self.assert_code("invalid_appdata_path", lambda: client.get_appdata("owned-app", path))
        self.assert_code("invalid_appdata_bytes", lambda: client.upload_appdata("owned-app", "file", b"x" * (MAX_APPDATA + 1)))
        self.assertEqual(self.requests, [])

    def test_existing_file_requires_explicit_replace(self):
        path = PREFIX + "apps/owned-app/appdata/file"
        self.files[path] = b"original"
        client = self.client()
        self.assert_code("appdata_already_exists", lambda: client.upload_appdata("owned-app", "file", b"replacement"))
        self.assertEqual(self.files[path], b"original")
        client.upload_appdata("owned-app", "file", b"replacement", replace=True)
        self.assertEqual(self.files[path], b"replacement")

    def test_empty_and_known_nonempty_directory_allow_distinct_new_files(self):
        client = self.client()
        client.upload_appdata("owned-app", "first", b"one")
        client.upload_appdata("owned-app", "second", b"two")
        app_reads = [p for m, p, _, _ in self.requests if m == "GET" and "/appdata/" in p]
        self.assertEqual(app_reads, [PREFIX + "apps/owned-app/appdata/"] * 2)
        self.assertEqual(sum(m == "POST" and "/appdata/" in p for m, p, _, _ in self.requests), 2)

    def test_unknown_or_partial_directory_never_authorizes_upload(self):
        path = PREFIX + "apps/owned-app/appdata/"
        payloads = [b'{"entries":[]}', b'[{"filename":"file"}]',
                    b'[{"name":"other","type":"file"}]',
                    b'[{"name":"other","type":"file","size":0,"more":true}]',
                    b'[{"name":"other","name":"hidden","type":"file","size":0}]',
                    b'[{"name":"other","type":"file","size":NaN}]',
                    b'[{"name":"other","type":"file","size":true}]',
                    b'[{"name":"../other","type":"file","size":0}]', b'not-json']
        client = self.client()
        for payload in payloads:
            with self.subTest(payload=payload):
                self.files[path] = payload
                self.assert_code("unrecognized_appdata_directory",
                                 lambda: client.upload_appdata("owned-app", "file", b"new"))
        self.assertFalse(any(m == "POST" and "/appdata/" in p for m, p, _, _ in self.requests))

    def test_directory_error_never_means_file_absent(self):
        client = self.client()
        for status in (404, 500, 201):
            with self.subTest(status=status):
                self.directory_status = status
                code = "unexpected_http_status" if status == 201 else "http_error"
                error = self.assert_code(code, lambda: client.upload_appdata("owned-app", "file", b"new"))
                self.assertEqual(error.http_status, status)
                self.assertFalse(error.ambiguous)
        self.assertFalse(any(m == "POST" and "/appdata/" in p for m, p, _, _ in self.requests))

    def test_server_failure_is_sanitized_ambiguous_and_never_replayed(self):
        self.fail_upload = True
        error = self.assert_code("http_error", lambda: self.client().upload_appdata("owned-app", "file", b"nonsecret"))
        self.assertTrue(error.ambiguous)
        self.assertEqual(error.http_status, 500)
        self.assertEqual(sum(m == "POST" and "/appdata/" in p for m, p, _, _ in self.requests), 1)

    def test_disconnect_after_write_is_ambiguous_and_never_replayed(self):
        self.disconnect_upload = True
        error = self.assert_code("transport_error", lambda: self.client().upload_appdata("owned-app", "file", b"nonsecret"))
        self.assertTrue(error.ambiguous)
        self.assertEqual(sum(m == "POST" and "/appdata/" in p for m, p, _, _ in self.requests), 1)

    def test_expired_read_token_refreshes_once(self):
        client = self.client()
        client.capability()
        self.reject_read_count = 1
        self.assertEqual(client.capability(), {"compute_nodes": []})
        self.assertEqual(self.auth_count, 2)
        read_headers = [h for m, _, h, _ in self.requests if m == "GET"]
        self.assertEqual([h["X-Token-Id"] for h in read_headers],
                         ["fixture-token", "fixture-token", "fixture-token-2"])

    def test_repeated_read_401_stops_after_one_refresh(self):
        self.reject_read_count = 3
        error = self.assert_code("http_error", self.client().capability)
        self.assertEqual(error.http_status, 401)
        self.assertEqual(self.auth_count, 2)
        self.assertEqual(sum(m == "GET" for m, _, _, _ in self.requests), 2)

    def test_expired_upload_token_is_never_retried_or_refreshed(self):
        self.reject_upload = True
        error = self.assert_code("http_error", lambda: self.client().upload_appdata("owned-app", "file", b"nonsecret"))
        self.assertEqual(error.http_status, 401)
        self.assertFalse(error.ambiguous)
        self.assertEqual(self.auth_count, 1)
        self.assertEqual(sum(m == "POST" and "/appdata/" in p for m, p, _, _ in self.requests), 1)
        self.assertEqual(self.files, {})

    def test_explicit_authentication_replaces_cached_token_without_returning_it(self):
        client = self.client()
        client.capability()
        self.assertIsNone(client.authenticate())
        client.capability()
        self.assertEqual(self.auth_count, 2)
        self.assertEqual(self.requests[-1][2]["X-Token-Id"], "fixture-token-2")

    def test_directory_read_is_owned_bounded_and_does_not_infer_absence(self):
        client = self.client()
        self.assert_code("app_not_owned_by_experiment", lambda: client.appdata_directory("another-app"))
        self.assertEqual(self.requests, [])
        self.files[PREFIX + "apps/owned-app/appdata/"] = b"unrecognized-not-an-empty-directory"
        self.assertEqual(client.appdata_directory("owned-app"), b"unrecognized-not-an-empty-directory")
        self.assert_code("http_error", lambda: client.appdata_directory("owned-app", "missing-parent"))
        self.files[PREFIX + "apps/owned-app/appdata/large/"] = b"x" * (MAX_APPDATA + 1)
        self.assert_code("response_too_large", lambda: client.appdata_directory("owned-app", "large"))


if __name__ == "__main__":
    unittest.main()
