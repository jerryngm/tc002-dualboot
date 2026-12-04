#!/usr/bin/env python3
"""Exercise a stage1 binary built with TC002_SWITCHER_TEST on Linux."""

import argparse
import concurrent.futures
import contextlib
import hashlib
import http.client
from http.cookies import SimpleCookie
from html.parser import HTMLParser
import json
import os
from pathlib import Path
import select
import socket
import subprocess
import tempfile
import threading
import time
import unittest
from urllib.parse import urlencode


OLD_PASSWORD = "test-password-before"
NEW_PASSWORD = "test-password-after"
HTTP_IO_TIMEOUT = 15
BINARY = None


class SwitchForm(HTMLParser):
    def __init__(self, html):
        super().__init__()
        self.action = None
        self.tokens = []
        self.feed(html)

    def handle_starttag(self, tag, attributes):
        attributes = dict(attributes)
        if tag == "form":
            self.action = attributes.get("action")
        if tag == "input" and self.action == "/switch" and attributes.get("name") == "token":
            self.tokens.append(attributes["value"])

    def handle_endtag(self, tag):
        if tag == "form":
            self.action = None


def request(port, method, path, form=None, **headers):
    if form is not None:
        headers.setdefault("Content-Type", "application/x-www-form-urlencoded")
        headers.setdefault("Origin", f"http://127.0.0.1:{port}")
        form = urlencode(form)
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=HTTP_IO_TIMEOUT)
    try:
        connection.request(method, path, body=form, headers=headers)
        response = connection.getresponse()
        return response.status, response.headers, response.read().decode()
    finally:
        connection.close()


def port_for_server():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def switcher_env(media):
    return {**os.environ, "TC002_WEB_TEST_ROOT": str(media), "TC002_WEB_NO_REBOOT": "1"}


class SwitcherTests(unittest.TestCase):
    def setUp(self):
        self.temp_dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp_dir.cleanup)
        self.media = Path(self.temp_dir.name) / "tc002boot"
        self.media.mkdir()
        self.auth = self.media / "switcher.auth"
        self.auth.write_text("unclaimed\n")
        self.boot_mode = self.media / "boot.mode"

    @contextlib.contextmanager
    def server(self):
        port = port_for_server()
        with tempfile.TemporaryFile() as output:
            process = subprocess.Popen(
                [BINARY, "--web", str(port)],
                env=switcher_env(self.media), stdout=output, stderr=output,
            )
            try:
                deadline = time.monotonic() + 6
                while True:
                    try:
                        with socket.create_connection(("127.0.0.1", port), timeout=0.2):
                            break
                    except OSError:
                        if process.poll() is not None or time.monotonic() >= deadline:
                            output.seek(0)
                            self.fail(f"switcher did not start: {output.read().decode()}")
                        time.sleep(0.02)
                yield port
            finally:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait(timeout=3)
                        self.fail("switcher failed to terminate within five seconds")
                    self.assertEqual(process.returncode, 0, "switcher exited uncleanly")

    def configure_password(self, password):
        result = subprocess.run(
            [BINARY, "--set-password"], input=password + "\n", text=True,
            capture_output=True, env=switcher_env(self.media), timeout=HTTP_IO_TIMEOUT,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(password, result.stdout + result.stderr)
        record = self.auth.read_text()
        self.assertNotIn(password, record)
        algorithm, rounds, salt, verifier = record.strip().split(":")
        self.assertEqual((algorithm, rounds), ("pbkdf2-sha256", "600000"))
        self.assertEqual(len(bytes.fromhex(salt)), 16)
        expected = hashlib.pbkdf2_hmac("sha256", password.encode(), bytes.fromhex(salt), int(rounds))
        self.assertEqual(verifier, expected.hex())

    def login(self, port, password):
        status, headers, _ = request(port, "POST", "/login", {"password": password})
        self.assertIn(status, (200, 302, 303))
        cookies = SimpleCookie()
        cookies.load(headers["Set-Cookie"])
        self.assertTrue(cookies)
        self.assertTrue(all(cookie["httponly"] for cookie in cookies.values()))
        session = "; ".join(f"{cookie.key}={cookie.value}" for cookie in cookies.values())
        status, _, html = request(port, "GET", "/", Cookie=session)
        self.assertEqual(status, 200)
        tokens = SwitchForm(html).tokens
        self.assertTrue(tokens, "authenticated page did not contain a switch token")
        return session, tokens[0]

    def assert_rejected(self, response):
        self.assertGreaterEqual(response[0], 400, response)

    def test_public_routes_and_duplicate_listener(self):
        with self.server() as port:
            status, _, html = request(port, "GET", "/")
            self.assertEqual(status, 200)
            self.assertIn("/claim", html)
            status, _, body = request(port, "GET", "/api/status")
            self.assertEqual(status, 200)
            state = json.loads(body)
            self.assertIn(state["running"], ("stock", "usb"))
            self.assertEqual(state["boot_mode"], "usb")
            self.assertTrue(state["sda1_ready"])
            status, headers, _ = request(port, "GET", "/switch?mode=stock")
            self.assertEqual(status, 405)
            self.assertEqual(headers["Allow"], "POST")
            self.assertEqual(request(port, "GET", "/favicon.ico")[0], 204)
            self.assertEqual(request(port, "GET", "/missing")[0], 404)
            self.assertFalse(self.boot_mode.exists())
            second = subprocess.run(
                [BINARY, "--web", str(port)], env=switcher_env(self.media),
                capture_output=True, timeout=5,
            )
            self.assertEqual(second.returncode, 0, second.stderr)
            self.assertEqual(request(port, "GET", "/")[0], 200)
        with socket.socket() as sock:
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            sock.bind(("127.0.0.1", port))

    def test_one_claim_across_concurrent_same_media_requests(self):
        with self.server() as first_port, self.server() as second_port:
            gate = threading.Barrier(2, timeout=3)

            def claim(port, password):
                gate.wait()
                return request(port, "POST", "/claim", {"password": password})[0]

            credentials = [(first_port, OLD_PASSWORD), (second_port, NEW_PASSWORD)]
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
                responses = [pool.submit(claim, *entry) for entry in credentials]
                statuses = [response.result(timeout=HTTP_IO_TIMEOUT + 5) for response in responses]
            winners = [index for index, status in enumerate(statuses) if 200 <= status < 400]
            self.assertEqual(len(winners), 1, statuses)
            winner = winners[0]
            self.assertGreaterEqual(statuses[1 - winner], 400)
            self.login(first_port, credentials[winner][1])
            losing_password = credentials[1 - winner][1]
            self.assert_rejected(request(second_port, "POST", "/login", {"password": losing_password}))

    def test_switch_requires_cookie_token_and_same_origin(self):
        self.configure_password(OLD_PASSWORD)
        with self.server() as port:
            status, _, page = request(port, "GET", "/")
            self.assertEqual(status, 200)
            self.assertIn("/login", page)
            self.assertNotIn("/claim", page)
            cookie, token = self.login(port, OLD_PASSWORD)
            form = {"mode": "stock", "token": token}
            self.assert_rejected(request(port, "POST", "/switch", form))
            self.assert_rejected(request(port, "POST", "/switch", {**form, "token": "wrong"}, Cookie=cookie))
            self.assert_rejected(request(port, "POST", "/switch", form, Cookie=cookie, Origin="http://example.invalid"))
            self.assertEqual(request(port, "POST", "/switch", {**form, "mode": "invalid"}, Cookie=cookie)[0], 400)
            self.assertFalse(self.boot_mode.exists())

    def test_fragmented_switch_commits_exact_mode(self):
        self.configure_password(OLD_PASSWORD)
        fail_marker = self.media / "softboot.fail"
        fail_marker.touch()
        state_file = self.media / "state.txt"
        state_file.write_bytes(b"attempts=2\nlast=booting\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            origin = f"http://127.0.0.1:{port}"
            form = urlencode({"mode": "stock", "token": token})
            headers = (
                f"POST /switch HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nOrigin: {origin}\r\n"
                f"Cookie: {cookie}\r\nContent-Type: application/x-www-form-urlencoded\r\n"
                f"Content-Length: {len(form)}\r\nAccept: application/json\r\nConnection: close\r\n\r\n"
            )
            with socket.create_connection(("127.0.0.1", port), timeout=HTTP_IO_TIMEOUT) as sock:
                sock.sendall((headers + form[:3]).encode())
                self.assertFalse(select.select([sock], [], [], 0.05)[0], "server answered with incomplete body")
                sock.sendall(form[3:].encode())
                response = http.client.HTTPResponse(sock)
                response.begin()
                body = response.read()
                self.assertEqual(response.status, 200, body)
                self.assertEqual(json.loads(body), {"rebooting": True})
            self.assertEqual(self.boot_mode.read_bytes(), b"stock\n")
            self.assertEqual((self.media / "switcher.log").read_bytes(), b"stock\n")
            self.assertTrue(fail_marker.exists())
            result = request(port, "POST", "/switch", {"mode": "usb", "token": token}, Cookie=cookie)
            self.assertEqual(result[0], 200, result)
            self.assertEqual(self.boot_mode.read_bytes(), b"usb\n")
            self.assertEqual((self.media / "switcher.log").read_bytes(), b"usb\n")
            self.assertFalse(fail_marker.exists())
            self.assertEqual(state_file.read_bytes(), b"attempts=2\nlast=booting\n")

    def test_ambiguous_or_oversized_requests_cannot_change_boot_mode(self):
        self.configure_password(OLD_PASSWORD)
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            valid_body = urlencode({"mode": "stock", "token": token})
            headers = (
                f"POST /switch HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\n"
                f"Origin: http://127.0.0.1:{port}\r\nCookie: {cookie}\r\n"
                "Content-Type: application/x-www-form-urlencoded\r\n"
            )
            bad_framing = (
                f"Content-Length: {len(valid_body)}\r\nContent-Length: 0",
                f"Content-Length: {len(valid_body)}\r\nTransfer-Encoding: chunked",
                "Content-Length: 5000",
            )
            for framing in bad_framing:
                with self.subTest(framing=framing):
                    with socket.create_connection(("127.0.0.1", port), timeout=HTTP_IO_TIMEOUT) as sock:
                        sock.sendall((headers + framing + "\r\n\r\n" + valid_body).encode())
                        response = http.client.HTTPResponse(sock)
                        response.begin()
                        self.assertEqual(response.status, 400, response.read())
                    self.assertFalse(self.boot_mode.exists())

    def test_password_rotation_revokes_old_sessions(self):
        self.configure_password(OLD_PASSWORD)
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            old_verifier = self.auth.read_bytes()
            self.configure_password(NEW_PASSWORD)
            self.assertNotEqual(self.auth.read_bytes(), old_verifier)
            result = request(port, "POST", "/switch", {"mode": "stock", "token": token}, Cookie=cookie)
            self.assert_rejected(result)
            self.assert_rejected(request(port, "POST", "/login", {"password": OLD_PASSWORD}))
            self.assertFalse(self.boot_mode.exists())
            self.login(port, NEW_PASSWORD)

    def test_tool_verifier_loads_on_first_visit(self):
        # Match tc002-tool's on-disk contract using an independent KDF.
        # A long encoded password also exercises the HMAC key-hashing path.
        password = "abc% +== é" * 8
        salt = bytes(range(16))
        verifier = hashlib.pbkdf2_hmac("sha256", password.encode(), salt, 600000).hex()
        self.auth.write_text(f"pbkdf2-sha256:600000:{salt.hex()}:{verifier}\n")
        with self.server() as port:
            status, _, page = request(port, "GET", "/")
            self.assertEqual(status, 200)
            self.assertIn("/login", page)
            self.assertNotIn("/claim", page)
            self.assertNotIn(verifier, page)
            self.login(port, password)

    def test_claimed_media_never_reopens_enrollment_on_auth_damage(self):
        self.configure_password(OLD_PASSWORD)
        for verifier in (None, b"damaged verifier\n"):
            with self.subTest(verifier=verifier):
                if verifier is None:
                    self.auth.unlink()
                else:
                    self.auth.write_bytes(verifier)
                with self.server() as port:
                    status, _, page = request(port, "GET", "/")
                    self.assertLess(status, 600)
                    self.assertNotIn("/claim", page)
                    self.assert_rejected(request(port, "POST", "/claim", {"password": NEW_PASSWORD}))
                    self.assert_rejected(request(port, "POST", "/login", {"password": OLD_PASSWORD}))
                    self.assertFalse(self.boot_mode.exists())

    def test_missing_media_leaves_boot_state_unchanged(self):
        self.auth.unlink()
        self.media.rmdir()
        with self.server() as port:
            self.assert_rejected(request(port, "POST", "/claim", {"password": OLD_PASSWORD}))
            self.assert_rejected(request(port, "POST", "/switch", {"mode": "stock"}))
            self.assertFalse(self.media.exists())

    def test_removing_media_revokes_an_existing_session(self):
        self.configure_password(OLD_PASSWORD)
        self.boot_mode.write_bytes(b"usb\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            removed = self.media.rename(self.media.with_name("removed"))
            result = request(port, "POST", "/switch", {"mode": "stock", "token": token}, Cookie=cookie)
            self.assert_rejected(result)
            self.assertEqual((removed / "boot.mode").read_bytes(), b"usb\n")
            self.assertFalse(self.media.exists())

    def test_read_only_boot_state_rejects_authorized_write(self):
        self.assertNotEqual(os.geteuid(), 0, "run as a non-root user to test write failures")
        self.configure_password(OLD_PASSWORD)
        self.boot_mode.write_bytes(b"usb\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            self.media.chmod(0o555)
            try:
                result = request(port, "POST", "/switch", {"mode": "stock", "token": token}, Cookie=cookie)
                self.assert_rejected(result)
                self.assertEqual(self.boot_mode.read_bytes(), b"usb\n")
                self.assertEqual(request(port, "GET", "/api/status")[0], 200)
            finally:
                self.media.chmod(0o755)

    def test_content_type_charset_and_trailing_ows_accepted(self):
        self.configure_password(OLD_PASSWORD)
        with self.server() as port:
            status, headers, _ = request(
                port, "POST", "/login", {"password": OLD_PASSWORD},
                **{
                    "Content-Type": "application/x-www-form-urlencoded; charset=UTF-8 \t",
                    "Origin": f"http://127.0.0.1:{port} ",
                    "Host": f"127.0.0.1:{port}\t ",
                },
            )
            self.assertEqual(status, 303)
            cookies = SimpleCookie()
            cookies.load(headers["Set-Cookie"])
            cookie = "; ".join(f"{c.key}={c.value}" for c in cookies.values())
            _, _, html = request(port, "GET", "/", Cookie=cookie)
            token = SwitchForm(html).tokens[0]
            status, _, _ = request(
                port, "POST", "/switch", {"mode": "stock", "token": token},
                Cookie=cookie,
                **{"Content-Type": 'application/x-www-form-urlencoded; charset="utf-8"'},
            )
            self.assertEqual(status, 200)
            self.assertEqual(self.boot_mode.read_bytes(), b"stock\n")

    def test_missing_origin_rejected_on_all_posts(self):
        self.configure_password(OLD_PASSWORD)
        with self.server() as port:
            for path, body in (
                ("/claim", {"password": OLD_PASSWORD}),
                ("/login", {"password": OLD_PASSWORD}),
                ("/switch", {"mode": "stock", "token": "0" * 64}),
            ):
                encoded = urlencode(body)
                raw = (
                    f"POST {path} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\n"
                    f"Content-Type: application/x-www-form-urlencoded\r\n"
                    f"Content-Length: {len(encoded)}\r\nConnection: close\r\n\r\n{encoded}"
                ).encode()
                with socket.create_connection(("127.0.0.1", port), timeout=HTTP_IO_TIMEOUT) as sock:
                    sock.sendall(raw)
                    response = http.client.HTTPResponse(sock)
                    response.begin()
                    self.assertEqual(response.status, 403, (path, response.read()))

    def test_slow_stalled_request_recovers_for_next_client(self):
        with self.server() as port:
            with socket.create_connection(("127.0.0.1", port), timeout=HTTP_IO_TIMEOUT) as slow:
                slow.sendall(b"GET / HTTP/1.1\r\nHost: 127.0.0.1\r\n")
                # Server enforces 3s total request deadline, then returns 400 and serves next request.
                response = http.client.HTTPResponse(slow)
                response.begin()
                self.assertEqual(response.status, 400)
            self.assertEqual(request(port, "GET", "/api/status")[0], 200)

    def test_cli_set_password_error_paths(self):
        for pw in ("", "bad\nline", "bad\x7fdel"):
            res = subprocess.run(
                [BINARY, "--set-password"], input=pw + "\n", text=True,
                capture_output=True, env=switcher_env(self.media), timeout=HTTP_IO_TIMEOUT,
            )
            self.assertNotEqual(res.returncode, 0)
        self.auth.write_text("damaged\n")
        res = subprocess.run(
            [BINARY, "--set-password"], input=OLD_PASSWORD + "\n", text=True,
            capture_output=True, env=switcher_env(self.media), timeout=HTTP_IO_TIMEOUT,
        )
        self.assertNotEqual(res.returncode, 0)
        self.auth.unlink()
        res = subprocess.run(
            [BINARY, "--set-password"], input=OLD_PASSWORD + "\n", text=True,
            capture_output=True, env=switcher_env(self.media), timeout=HTTP_IO_TIMEOUT,
        )
        self.assertNotEqual(res.returncode, 0)
        self.auth.write_text("unclaimed\n")
        self.media.chmod(0o555)
        try:
            res = subprocess.run(
                [BINARY, "--set-password"], input=OLD_PASSWORD + "\n", text=True,
                capture_output=True, env=switcher_env(self.media), timeout=HTTP_IO_TIMEOUT,
            )
            self.assertNotEqual(res.returncode, 0)
        finally:
            self.media.chmod(0o755)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    args, test_args = parser.parse_known_args()
    BINARY = str(args.binary.resolve(strict=True))
    unittest.main(argv=[__file__, *test_args])
