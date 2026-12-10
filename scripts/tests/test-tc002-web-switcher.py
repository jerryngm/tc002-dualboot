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
    """Collects /switch tokens and the /rootfs forms (token, hidden fields, buttons)."""

    def __init__(self, html):
        super().__init__()
        self.action = None
        self.tokens = []
        self.rootfs_forms = []
        self.restart_forms = []
        self.form = None
        self.last_button = None
        self.feed(html)

    @property
    def rootfs_tokens(self):
        return [form["token"] for form in self.rootfs_forms]

    @property
    def rootfs_titles(self):
        return {value: title for form in self.rootfs_forms for value, title in form["titles"].items()}

    @property
    def rootfs_submit_titles(self):
        return [title for form in self.rootfs_forms for title in form["submit_titles"]]

    @property
    def rootfs_buttons(self):
        return [button for form in self.rootfs_forms for button in form["buttons"]]

    def handle_starttag(self, tag, attributes):
        attributes = dict(attributes)
        if tag == "form":
            self.action = attributes.get("action")
            self.form = None
            if self.action == "/rootfs":
                self.form = {"token": None, "hidden": {}, "buttons": [], "fields": [],
                             "titles": {}, "submit_titles": []}
                self.rootfs_forms.append(self.form)
        if tag == "input" and self.action == "/switch" and attributes.get("name") == "token":
            self.tokens.append(attributes["value"])
        if self.action == "/rootfs":
            form = self.form
            if tag == "button" and attributes.get("value") == "restart" and form in self.rootfs_forms:
                # The Restart clock form is kept apart from the root filesystem controls.
                self.rootfs_forms.remove(form)
                self.restart_forms.append(form)
            if tag == "input" and attributes.get("type") == "hidden":
                if attributes.get("name") == "token":
                    form["token"] = attributes["value"]
                else:
                    form["hidden"][attributes.get("name")] = attributes.get("value")
            elif tag == "input":
                form["fields"].append(attributes.get("name"))
            elif tag == "button" and attributes.get("name"):
                value = attributes.get("value")
                form["buttons"].append((attributes["name"], value))
                form["titles"][value] = attributes.get("title")
                self.last_button = ("named", value)
            elif tag == "button":
                form["submit_titles"].append(attributes.get("title"))
                self.last_button = ("submit", len(form["submit_titles"]) - 1)
            elif tag == "span" and attributes.get("class") == "h" and self.last_button:
                label = attributes.get("aria-label")
                kind, key = self.last_button
                if kind == "named" and not form["titles"][key]:
                    form["titles"][key] = label
                elif kind == "submit" and not form["submit_titles"][key]:
                    form["submit_titles"][key] = label
                self.last_button = None

    def handle_endtag(self, tag):
        if tag == "form":
            self.action = None
            self.last_button = None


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


def switcher_env(media, extra=None):
    return {**os.environ, "TC002_WEB_TEST_ROOT": str(media), "TC002_WEB_NO_REBOOT": "1",
            **(extra or {})}


def snapshot(root):
    """Content, mode and mtime of every entry below root, to prove nothing changed."""
    state = {}
    for path in sorted(Path(root).rglob("*")):
        info = path.lstat()
        body = path.read_bytes() if path.is_file() and not path.is_symlink() else None
        state[str(path.relative_to(root))] = (body, info.st_mode, info.st_mtime_ns)
    return state


class SwitcherTests(unittest.TestCase):
    def setUp(self):
        self.temp_dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp_dir.cleanup)
        self.media = Path(self.temp_dir.name) / "tc002boot"
        self.media.mkdir()
        self.auth = self.media / "switcher.auth"
        self.auth.write_text("unclaimed\n")
        self.boot_mode = self.media / "boot.mode"
        self.rootfs = Path(self.temp_dir.name) / "rootfs"
        self.extra_env = {}
        self.output = None
        self.port = None

    @contextlib.contextmanager
    def server(self):
        port = port_for_server()
        with tempfile.TemporaryFile() as output:
            process = subprocess.Popen(
                [BINARY, "--web", str(port)],
                env=switcher_env(self.media, self.extra_env), stdout=output, stderr=output,
            )
            self.output = output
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
                self.port = port
                yield port
            finally:
                self.port = None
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

    # ---- root filesystem portal -------------------------------------------------

    def use_usb(self, usb=True):
        self.rootfs.mkdir(exist_ok=True)
        self.extra_env = {"TC002_WEB_TEST_USB": "1" if usb else "0",
                          "TC002_WEB_TEST_ROOTFS": str(self.rootfs)}

    def signed_in_page(self, port):
        cookie, token = self.login(port, OLD_PASSWORD)
        status, _, html = request(port, "GET", "/", Cookie=cookie)
        self.assertEqual(status, 200)
        return cookie, token, html

    def rootfs_post(self, port, cookie, token, fields=None, **headers):
        form = {"token": token, **(fields or {})}
        return request(port, "POST", "/rootfs", form, Cookie=cookie, **headers)

    def reboot_skips(self):
        if self.port is not None:
            # Synchronize with the single-threaded accept loop so post-response
            # reboot handling for the previous request has completed and flushed.
            request(self.port, "GET", "/favicon.ico")
        self.output.seek(0)
        return self.output.read().decode().count("TEST_REBOOT_SKIPPED")

    def media_files(self):
        return {path.name for path in self.media.iterdir()}

    def write_rootfs(self, name, data):
        path = self.rootfs / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data if isinstance(data, bytes) else data.encode())

    def test_stock_shows_notice_and_no_rootfs_forms(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb(False)
        self.write_rootfs("mode", "persistent\n")
        self.write_rootfs("status", "SHOULD-NOT-SHOW\n")
        before = snapshot(self.rootfs)
        with self.server() as port:
            cookie, token, html = self.signed_in_page(port)
            self.assertIn("Root filesystem", html)
            self.assertIn("available when booted from USB", html)
            self.assertNotIn("SHOULD-NOT-SHOW", html)
            form = SwitchForm(html)
            self.assertEqual(form.rootfs_forms, [])
            # Only the Restart clock form posts to /rootfs in stock mode.
            self.assertEqual(html.count('action="/rootfs"'), 1)
            self.assertEqual(len(form.restart_forms), 1)
            self.assertIn("Recent results", html)
            self.assertIn("Stage1 state", html)
            self.assertIn("Microphone MCU", html)
            result = self.rootfs_post(port, cookie, token, {"action": "clean"})
            self.assertEqual(result[0], 409, result)
            # Authentication is still checked before the stock refusal.
            self.assertEqual(self.rootfs_post(port, "", token, {"action": "clean"})[0], 403)
            self.assertEqual(self.reboot_skips(), 0)
        self.assertEqual(self.media_files(), {"switcher.auth"})
        self.assertEqual(snapshot(self.rootfs), before)

    def test_stock_section_also_shows_results_state_and_mcu(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb(False)
        (self.media / "provision").mkdir()
        (self.media / "provision" / "result.txt").write_text("stock-result-line\n")
        (self.media / "state.txt").write_text("attempts=1\n")
        (self.media / "mcu.status").write_text("read=ok\n")
        with self.server() as port:
            _, _, html = self.signed_in_page(port)
            for text in ("stock-result-line", "<dt>Unconfirmed attempts</dt><dd>1</dd>",
                         "<dt>Chip read</dt><dd>ok</dd>"):
                self.assertIn(text, html)

    def test_usb_empty_state_reports_no_record(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        with self.server() as port:
            _, token, html = self.signed_in_page(port)
            self.assertIn("<dd>Clean (root changes reset every boot)</dd>", html)
            self.assertNotIn("<dd>Persistent", html)
            self.assertIn("No record", html)
            self.assertEqual(html.count("No record."), 5, html)
            self.assertNotIn("Held:", html)
            self.assertNotIn("restored project files", html)
            self.assertNotIn("available when booted from USB", html)

    def test_usb_missing_rootfs_directory_does_not_break_page(self):
        self.configure_password(OLD_PASSWORD)
        self.extra_env = {"TC002_WEB_TEST_USB": "1",
                          "TC002_WEB_TEST_ROOTFS": str(self.rootfs / "absent")}
        with self.server() as port:
            _, token, html = self.signed_in_page(port)
            self.assertIn("Clean", html)
            self.assertIn("No record", html)
            result = self.rootfs_post(port, *self.login(port, OLD_PASSWORD), {"action": "safe"})
            self.assertEqual(result[0], 409, result)
            result = self.rootfs_post(port, *self.login(port, OLD_PASSWORD), {"action": "resume"})
            self.assertEqual(result[0], 200, result)

    def test_usb_status_mode_hold_and_buttons(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("status", "boot 7 ok\n")
        (self.media / "provision").mkdir()
        (self.media / "state.txt").write_text("attempts=0\nlast=ok\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            page = lambda: request(port, "GET", "/", Cookie=cookie)[2]
            # No mode file: clean, offer persistent.
            html = page()
            self.assertIn("<dd>Clean (root changes reset every boot)</dd>", html)
            self.assertIn("boot 7 ok", html)
            self.assertIn("<dd>None</dd>", html)
            self.assertIn("<dt>Unconfirmed attempts</dt><dd>0</dd>", html)
            form = SwitchForm(html)
            self.assertEqual(len(form.rootfs_forms), 2)
            self.assertTrue(all(t == token for t in form.rootfs_tokens))
            self.assertEqual(form.rootfs_buttons, [("action", "persistent")])
            self.assertNotIn("Safe boot once", html)
            self.assertTrue(form.rootfs_titles["persistent"])
            self.assertEqual(len(form.rootfs_submit_titles), 1)
            self.assertTrue(form.rootfs_submit_titles[0])
            reset = form.rootfs_forms[1]
            self.assertEqual(reset["hidden"], {"action": "reset"})
            self.assertEqual(reset["fields"], ["confirm"])
            # Any value other than exactly "persistent\n" is clean.
            for content in ("persistent", "Persistent\n", "persistent\r\n", "clean\n", ""):
                self.write_rootfs("mode", content)
                html = page()
                self.assertIn("<dd>Clean (root changes reset every boot)</dd>", html, content)
                self.assertNotIn("<dd>Persistent", html, content)
            # Persistent: offer clean; resume only when held.
            self.write_rootfs("mode", "persistent\n")
            html = page()
            self.assertIn("<dd>Persistent (root changes kept)</dd>", html)
            self.assertNotIn("<dd>Clean (", html)
            form = SwitchForm(html)
            self.assertEqual(form.rootfs_buttons, [("action", "clean"), ("action", "safe")])
            self.assertTrue(form.rootfs_titles["clean"])
            self.assertTrue(form.rootfs_titles["safe"])
            self.assertTrue(form.rootfs_submit_titles[0])
            self.assertNotIn("Held:", html)
            self.write_rootfs("held", "")
            html = page()
            self.assertIn("Held:", html)
            self.assertNotIn("<dd>None</dd>", html)
            form = SwitchForm(html)
            self.assertEqual(form.rootfs_buttons, [
                ("action", "clean"), ("action", "resume"), ("action", "safe")])
            for value in ("clean", "resume", "safe"):
                self.assertTrue(form.rootfs_titles[value], value)
            # Held while clean offers resume next to the persistent switch, but no safe boot.
            self.write_rootfs("mode", "clean\n")
            form = SwitchForm(page())
            self.assertEqual(form.rootfs_buttons, [("action", "persistent"), ("action", "resume")])
            self.assertTrue(form.rootfs_titles["persistent"])
            self.assertTrue(form.rootfs_titles["resume"])

    def test_usb_shadow_list_uses_highest_numeric_set_and_truncates(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("shadowed/2/list", "set-two-entry\n")
        self.write_rootfs("shadowed/10/list", "set-ten-first\nset-ten-second\n")
        self.write_rootfs("shadowed/99x/list", "not-a-set\n")
        self.write_rootfs("shadowed/notes", "not-a-dir\n")
        with self.server() as port:
            cookie, _ = self.login(port, OLD_PASSWORD)
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertIn("(set 10)", html)
            self.assertIn("<pre>set-ten-first\nset-ten-second\n</pre>", html)
            for text in ("set-two-entry", "not-a-set", "More entries"):
                self.assertNotIn(text, html)
            # Exactly at the limit is not a cut; one byte past it is.
            lines = [f"file-{i:04d}-" + "x" * 10 + "\n" for i in range(200)]
            self.write_rootfs("shadowed/11/list", "".join(lines))
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertIn("(set 11)", html)
            self.assertIn("More entries are listed in shadowed/11/list.", html)
            shown = html.split("<pre>", 2)[1].split("</pre>")[0]
            shown_lines = shown.splitlines(keepends=True)
            self.assertEqual(shown_lines, lines[:len(shown_lines)])
            self.assertTrue(shown.endswith("\n"))
            self.assertLessEqual(len(shown), 1023)
            self.assertGreater(len(shown), 1023 - len(lines[0]))
            self.assertNotIn(lines[-1], html)
            small = "a" * 1022 + "\n"
            self.write_rootfs("shadowed/12/list", small)
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertNotIn("More entries", html)
            self.assertIn(small, html)
            self.write_rootfs("shadowed/13/list", "b" * 1022 + "\nc\n")
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertIn("More entries are listed in shadowed/13/list.", html)
            self.assertNotIn(">c<", html)

    def test_usb_shadow_set_without_list_reports_no_record(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        (self.rootfs / "shadowed" / "4").mkdir(parents=True)
        with self.server() as port:
            cookie, _ = self.login(port, OLD_PASSWORD)
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertIn("(set 4)", html)
            self.assertEqual(html.count("No record."), 6, html)

    def test_result_tail_is_cut_at_a_line_boundary(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        (self.media / "provision").mkdir()
        result = self.media / "provision" / "result.txt"
        with self.server() as port:
            cookie, _ = self.login(port, OLD_PASSWORD)
            result.write_text("only-line\n")
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertIn("<pre>only-line\n</pre>", html)
            self.assertNotIn("earlier lines omitted", html)
            lines = [f"result-{i:05d}\n" for i in range(1000)]
            result.write_text("".join(lines))
            html = request(port, "GET", "/", Cookie=cookie)[2]
            body = html.split("Recent results", 1)[1].split("</h3><pre>", 1)[1].split("</pre>")[0]
            self.assertTrue(body.startswith("(earlier lines omitted)\n"))
            shown = body.split("\n", 1)[1].splitlines(keepends=True)
            self.assertEqual(shown, lines[-len(shown):])
            self.assertIn(lines[-1], html)
            self.assertNotIn(lines[0], html)
            self.assertLessEqual(sum(map(len, shown)), 2047)
            self.assertGreater(sum(map(len, shown)), 2047 - len(lines[0]))

    def test_result_tail_without_trailing_newline_keeps_last_line(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        (self.media / "provision").mkdir()
        lines = [f"r{i:05d}\n" for i in range(1000)]
        (self.media / "provision" / "result.txt").write_text("".join(lines) + "final-partial")
        with self.server() as port:
            cookie, _ = self.login(port, OLD_PASSWORD)
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertIn("earlier lines omitted", html)
            self.assertIn("final-partial</pre>", html)

    def test_mcu_status_only_shows_allowlisted_keys(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        (self.media / "mcu.status").write_text(
            "uid=SECRETUID\nread=ok\nserial=SECRETSERIAL\nversion=1.2.3\nreadx=NOT-ALLOWED\n"
            "installed=1.2.2\nfirmware=fw-abc\n  consent=indented\nconsent=granted\nvoltage=3300\n")
        with self.server() as port:
            cookie, _ = self.login(port, OLD_PASSWORD)
            html = request(port, "GET", "/", Cookie=cookie)[2]
            mcu = html.split("Microphone MCU", 1)[1].split("</h3><dl>", 1)[1].split("</dl>")[0]
            self.assertEqual(
                mcu,
                "<dt>Chip read</dt><dd>ok</dd>"
                "<dt>Chip firmware</dt><dd>1.2.3</dd>"
                "<dt>AWTRIX MCU build</dt><dd>1.2.2</dd>"
                "<dt>Update status</dt><dd>fw-abc</dd>"
                "<dt>Update consent</dt><dd>granted</dd>")
            for text in ("SECRET", "uid=", "serial=", "voltage", "NOT-ALLOWED", "indented"):
                self.assertNotIn(text, html)
            (self.media / "mcu.status").write_text("uid=only-private\n")
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertNotIn("only-private", html)
            self.assertNotIn("uid=", html)

    def test_file_values_are_escaped_and_control_bytes_masked(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        nasty = b"<script>alert(1)</script>\"&'\x01\x1b[31m caf\xc3\xa9\n"
        self.write_rootfs("status", nasty)
        self.write_rootfs("shadowed/1/list", nasty)
        (self.media / "provision").mkdir()
        (self.media / "provision" / "result.txt").write_bytes(nasty)
        (self.media / "state.txt").write_bytes(b"last=" + nasty)
        (self.media / "mcu.status").write_bytes(b"read=" + nasty + b"consent=" + nasty)
        escaped = "&lt;script&gt;alert(1)&lt;/script&gt;&quot;&amp;&#39;??[31m caf??"
        with self.server() as port:
            cookie, _ = self.login(port, OLD_PASSWORD)
            html = request(port, "GET", "/", Cookie=cookie)[2]
            self.assertNotIn("<script", html)
            self.assertNotIn("</script", html)
            self.assertNotIn("\x01", html)
            self.assertNotIn("\x1b", html)
            self.assertNotIn("é", html)
            self.assertNotIn("alert(1)</", html)
            # status, list, result, state and two mcu lines.
            self.assertEqual(html.count(escaped), 6, html)
            # Only the markup the page itself writes may contain angle brackets.
            self.assertEqual(html.count("<script"), 0)

    def test_file_values_with_nul_or_symlink_or_directory_show_no_record(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("status", b"NUL-BEFORE\x00after-secret\n")
        outside = Path(self.temp_dir.name) / "outside.txt"
        outside.write_text("LINKED-SECRET\n")
        (self.media / "state.txt").symlink_to(outside)
        (self.media / "mcu.status").mkdir()
        with self.server() as port:
            cookie, _ = self.login(port, OLD_PASSWORD)
            html = request(port, "GET", "/", Cookie=cookie)[2]
            for text in ("NUL-BEFORE", "after-secret", "LINKED-SECRET"):
                self.assertNotIn(text, html)
            self.assertEqual(request(port, "GET", "/api/status")[0], 200)

    def test_unsigned_visitors_see_no_rootfs_information(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("status", "PRIVATE-STATUS\n")
        self.write_rootfs("mode", "persistent\n")
        (self.media / "provision").mkdir()
        (self.media / "provision" / "result.txt").write_text("PRIVATE-RESULT\n")
        (self.media / "state.txt").write_text("PRIVATE-STATE\n")
        (self.media / "mcu.status").write_text("read=PRIVATE-MCU\n")
        with self.server() as port:
            for headers in ({}, {"Cookie": "tc002=" + "0" * 64}):
                html = request(port, "GET", "/", **headers)[2]
                self.assertNotIn("Root filesystem", html)
                self.assertNotIn("PRIVATE", html)
                self.assertNotIn("/rootfs", html)
                self.assertNotIn("Recent results", html)
            cookie, _ = self.login(port, OLD_PASSWORD)
            self.assertIn("PRIVATE-STATUS", request(port, "GET", "/", Cookie=cookie)[2])

    def test_api_status_has_no_rootfs_keys(self):
        self.configure_password(OLD_PASSWORD)
        for usb in (True, False):
            with self.subTest(usb=usb):
                self.use_usb(usb)
                self.write_rootfs("status", "PRIVATE-STATUS\n")
                self.write_rootfs("mode", "persistent\n")
                with self.server() as port:
                    cookie, _ = self.login(port, OLD_PASSWORD)
                    for headers in ({}, {"Cookie": cookie}):
                        status, _, body = request(port, "GET", "/api/status", **headers)
                        self.assertEqual(status, 200)
                        keys = set(json.loads(body))
                        self.assertLessEqual(keys, {
                            "running", "boot_mode", "softboot", "usb_booted", "sda1_ready",
                            "softboot_fail", "kernel", "uptime_sec", "usb_app", "usb_apps",
                            "reverted"})
                        self.assertNotIn("PRIVATE", body)
                        self.assertNotIn("rootfs", body.lower())
                        self.assertEqual(json.loads(body)["usb_booted"], usb)

    def test_mode_actions_write_provision_request(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        before = snapshot(self.rootfs)
        for action in ("clean", "persistent"):
            with self.subTest(action=action):
                (self.media / "provision" / "request.txt").unlink(missing_ok=True)
                (self.media / "switcher.log").unlink(missing_ok=True)
                with self.server() as port:
                    cookie, token = self.login(port, OLD_PASSWORD)
                    result = self.rootfs_post(port, cookie, token, {"action": action})
                    self.assertEqual(result[0], 200, result)
                    self.assertIn("Restarting the clock", result[2])
                    self.assertEqual(self.reboot_skips(), 1)
                self.assertEqual((self.media / "switcher.log").read_bytes(),
                                 f"rootfs {action}\n".encode())
                provision = self.media / "provision"
                self.assertEqual(provision.stat().st_mode & 0o777, 0o700)
                request_text = (provision / "request.txt").read_text()
                prefix = "schema=tc002-provision/6\nid="
                suffix = f"\napps=\ndefault_app=keep\ntoolbox=keep\nrootfs={action}\n"
                self.assertTrue(request_text.startswith(prefix), request_text)
                self.assertTrue(request_text.endswith(suffix), request_text)
                ident = request_text[len(prefix):-len(suffix)]
                self.assertRegex(ident, r"^[0-9a-f]{16}$")
                self.assertEqual({p.name for p in provision.iterdir()}, {"request.txt"})
                self.assertEqual(self.media_files(), {"switcher.auth", "switcher.log", "provision"})
                self.assertFalse(self.boot_mode.exists())
        self.assertEqual(snapshot(self.rootfs), before)

    def test_request_ids_are_unique_per_request(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        ids = set()
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for _ in range(4):
                (self.media / "provision" / "request.txt").unlink(missing_ok=True)
                self.assertEqual(self.rootfs_post(port, cookie, token, {"action": "clean"})[0], 200)
                ids.add((self.media / "provision" / "request.txt").read_text().split("\n")[1])
        self.assertEqual(len(ids), 4)

    def test_mode_action_uses_existing_provision_directory(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        (self.media / "provision").mkdir(mode=0o755)
        (self.media / "provision" / "result.txt").write_text("keep-me\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            self.assertEqual(self.rootfs_post(port, cookie, token, {"action": "persistent"})[0], 200)
        self.assertEqual((self.media / "provision" / "result.txt").read_text(), "keep-me\n")
        self.assertTrue((self.media / "provision" / "request.txt").is_file())
        self.assertEqual((self.media / "provision").stat().st_mode & 0o777, 0o755)

    def test_pending_request_blocks_mode_actions_without_writes(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        (self.media / "provision").mkdir()
        pending = self.media / "provision" / "request.txt"
        pending.write_text("schema=old\n")
        before = snapshot(self.media)
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for action in ("clean", "persistent"):
                result = self.rootfs_post(port, cookie, token, {"action": action})
                self.assertEqual(result[0], 409, result)
                self.assertIn("already waiting", result[2])
            self.assertEqual(self.reboot_skips(), 0)
            self.assertEqual(snapshot(self.media), before)
            self.assertFalse((self.media / "switcher.log").exists())
            # A pending request does not block the non-provisioning actions.
            self.assertEqual(self.rootfs_post(port, cookie, token, {"action": "resume"})[0], 200)
            self.assertEqual(pending.read_text(), "schema=old\n")

    def test_pending_request_symlink_also_blocks(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        (self.media / "provision").mkdir()
        (self.media / "provision" / "request.txt").symlink_to("dangling-target")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            self.assertEqual(self.rootfs_post(port, cookie, token, {"action": "clean"})[0], 409)
            self.assertFalse((self.media / "switcher.log").exists())

    def test_resume_safe_and_reset_effects(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("held", "")
        self.write_rootfs("mode", "persistent\n")
        self.write_rootfs("shadowed/1/list", "keep\n")
        before = snapshot(self.rootfs)
        cases = {
            "resume": {"rootfs.resume": b"resume\n"},
            "safe": {"rootfs.safe": b"safe\n", "boot.once": b""},
            "reset": {"rootfs.reset": b"reset\n"},
        }
        for action, files in cases.items():
            with self.subTest(action=action):
                for path in self.media.iterdir():
                    if path.name != "switcher.auth":
                        path.unlink()
                fields = {"action": action}
                if action == "reset":
                    fields["confirm"] = "RESET"
                with self.server() as port:
                    cookie, token = self.login(port, OLD_PASSWORD)
                    result = self.rootfs_post(port, cookie, token, fields)
                    self.assertEqual(result[0], 200, result)
                    self.assertEqual(self.reboot_skips(), 1)
                self.assertEqual((self.media / "switcher.log").read_bytes(),
                                 f"rootfs {action}\n".encode())
                for name, content in files.items():
                    self.assertEqual((self.media / name).read_bytes(), content, name)
                self.assertEqual(self.media_files(),
                                 {"switcher.auth", "switcher.log", *files}, action)
                self.assertFalse(self.boot_mode.exists())
        self.assertEqual(snapshot(self.rootfs), before)

    def test_safe_boot_truncates_existing_boot_once(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("mode", "persistent\n")
        (self.media / "boot.once").write_text("left-over\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            self.assertEqual(self.rootfs_post(port, cookie, token, {"action": "safe"})[0], 200)
        self.assertEqual((self.media / "boot.once").read_bytes(), b"")

    def test_rootfs_json_response(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("mode", "persistent\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            status, headers, body = self.rootfs_post(
                port, cookie, token, {"action": "safe"}, Accept="application/json")
            self.assertEqual(status, 200)
            self.assertEqual(json.loads(body), {"rebooting": True})
            self.assertTrue(headers["Content-Type"].startswith("application/json"))

    def test_reset_requires_exact_confirmation(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for confirm in (None, "", "reset", "Reset", "RESET ", " RESET", "RESETS", "RESE"):
                with self.subTest(confirm=confirm):
                    fields = {"action": "reset"}
                    if confirm is not None:
                        fields["confirm"] = confirm
                    result = self.rootfs_post(port, cookie, token, fields)
                    self.assertEqual(result[0], 400, result)
                    self.assertIn("RESET", result[2])
                    self.assertEqual(self.media_files(), {"switcher.auth"})
            self.assertEqual(self.reboot_skips(), 0)
            result = self.rootfs_post(port, cookie, token, {"action": "reset", "confirm": "RESET"})
            self.assertEqual(result[0], 200, result)
            self.assertEqual((self.media / "rootfs.reset").read_bytes(), b"reset\n")

    def test_confirm_with_other_actions_is_rejected(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for action in ("clean", "persistent", "resume", "safe", "bogus"):
                for confirm in ("RESET", "", "no"):
                    with self.subTest(action=action, confirm=confirm):
                        result = self.rootfs_post(
                            port, cookie, token, {"action": action, "confirm": confirm})
                        self.assertEqual(result[0], 400, result)
            self.assertEqual(self.media_files(), {"switcher.auth"})
            self.assertEqual(self.reboot_skips(), 0)

    def test_unknown_or_missing_action_is_rejected(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for fields in ({}, {"action": ""}, {"action": "CLEAN"}, {"action": "clean "},
                           {"action": "wipe"}, {"action": "../reset"}, {"action": "stock"}):
                with self.subTest(fields=fields):
                    result = self.rootfs_post(port, cookie, token, fields)
                    self.assertEqual(result[0], 400, result)
            self.assertEqual(self.media_files(), {"switcher.auth"})
            self.assertEqual(self.reboot_skips(), 0)

    def test_mode_app_or_password_with_action_is_rejected(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for extra in ({"mode": "stock"}, {"mode": "usb"}, {"app": "awtrix"},
                          {"password": OLD_PASSWORD}, {"mode": "usb", "app": "awtrix"}):
                for action in ("safe", "clean", "resume"):
                    with self.subTest(extra=extra, action=action):
                        result = self.rootfs_post(port, cookie, token, {"action": action, **extra})
                        self.assertEqual(result[0], 400, result)
            self.assertEqual(self.media_files(), {"switcher.auth"})
            self.assertFalse(self.boot_mode.exists())
            self.assertEqual(self.reboot_skips(), 0)

    def test_rootfs_requires_session_token_origin_and_post(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("mode", "persistent\n")
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            form = {"action": "safe", "token": token}
            self.assertEqual(request(port, "POST", "/rootfs", form)[0], 403)
            self.assertEqual(request(port, "POST", "/rootfs", {**form, "token": "wrong"},
                                     Cookie=cookie)[0], 403)
            self.assertEqual(request(port, "POST", "/rootfs", {**form, "token": token[:-1]},
                                     Cookie=cookie)[0], 403)
            self.assertEqual(request(port, "POST", "/rootfs", {"action": "safe"},
                                     Cookie=cookie)[0], 403)
            self.assertEqual(request(port, "POST", "/rootfs", form, Cookie="tc002=" + "0" * 64)[0], 403)
            self.assertEqual(request(port, "POST", "/rootfs", form, Cookie=cookie,
                                     Origin="http://example.invalid")[0], 403)
            self.assertEqual(request(port, "POST", "/rootfs", form, Cookie=cookie,
                                     **{"Content-Type": "text/plain"})[0], 400)
            status, headers, _ = request(port, "GET", "/rootfs")
            self.assertEqual(status, 405)
            self.assertEqual(headers["Allow"], "POST")
            self.assertEqual(self.media_files(), {"switcher.auth"})
            self.assertEqual(self.reboot_skips(), 0)
            # Control: the same request is accepted with everything in order.
            self.assertEqual(request(port, "POST", "/rootfs", form, Cookie=cookie)[0], 200)

    def test_rootfs_missing_origin_rejected(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            encoded = urlencode({"action": "safe", "token": token})
            raw = (
                f"POST /rootfs HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nCookie: {cookie}\r\n"
                f"Content-Type: application/x-www-form-urlencoded\r\n"
                f"Content-Length: {len(encoded)}\r\nConnection: close\r\n\r\n{encoded}"
            ).encode()
            with socket.create_connection(("127.0.0.1", port), timeout=HTTP_IO_TIMEOUT) as sock:
                sock.sendall(raw)
                response = http.client.HTTPResponse(sock)
                response.begin()
                self.assertEqual(response.status, 403, response.read())
            self.assertEqual(self.media_files(), {"switcher.auth"})

    def test_rootfs_session_revoked_by_password_rotation(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            self.configure_password(NEW_PASSWORD)
            self.assertEqual(self.rootfs_post(port, cookie, token, {"action": "safe"})[0], 403)
            self.assertEqual(self.media_files(), {"switcher.auth"})

    def test_rootfs_directory_is_never_modified(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("mode", "persistent\n")
        self.write_rootfs("status", "ok\n")
        self.write_rootfs("held", "")
        self.write_rootfs("shadowed/3/list", "a\nb\n")
        before = snapshot(self.rootfs)
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for _ in range(2):
                request(port, "GET", "/", Cookie=cookie)
            for fields in ({"action": "clean"}, {"action": "persistent"}, {"action": "resume"},
                           {"action": "safe"}, {"action": "reset", "confirm": "RESET"},
                           {"action": "reset"}, {"action": "bogus"}):
                (self.media / "provision" / "request.txt").unlink(missing_ok=True)
                self.rootfs_post(port, cookie, token, fields)
        self.assertEqual(snapshot(self.rootfs), before)

    def test_switch_rejects_action_and_confirm_fields(self):
        self.configure_password(OLD_PASSWORD)
        for usb in (True, False):
            self.use_usb(usb)
            with self.subTest(usb=usb), self.server() as port:
                cookie, token = self.login(port, OLD_PASSWORD)
                for extra in ({"action": "clean"}, {"confirm": "RESET"},
                              {"action": "reset", "confirm": "RESET"}, {"action": ""}):
                    for form in ({"mode": "stock"}, {"mode": "usb"}):
                        with self.subTest(extra=extra, form=form):
                            result = request(port, "POST", "/switch", {**form, "token": token, **extra},
                                             Cookie=cookie)
                            self.assertEqual(result[0], 400, result)
                self.assertFalse(self.boot_mode.exists())
                self.assertEqual(self.media_files(), {"switcher.auth"})
                # Control: a plain switch still works.
                self.assertEqual(request(port, "POST", "/switch", {"mode": "stock", "token": token},
                                         Cookie=cookie)[0], 200)
                self.boot_mode.unlink()
                (self.media / "switcher.log").unlink()

    def test_worst_case_escaped_input_still_renders_the_page(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("status", '"' * 255)
        self.write_rootfs("shadowed/1/list", ("&" * 49 + "\n") * 22)
        (self.media / "provision").mkdir()
        (self.media / "provision" / "result.txt").write_text(("'" * 49 + "\n") * 102)
        (self.media / "state.txt").write_text("last=" + "<" * 506)
        pad = ">" * 90
        (self.media / "mcu.status").write_text(
            "".join(f"{key}={pad}\n" for key in ("read", "version", "installed", "firmware", "consent")))
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            status, _, html = request(port, "GET", "/", Cookie=cookie)
            self.assertEqual(status, 200, html[:200])
            self.assertIn("&quot;" * 255, html)
            self.assertIn("More entries are listed in shadowed/1/list.", html)
            self.assertIn("&amp;" * 49 + "\n", html)
            self.assertIn("earlier lines omitted", html)
            self.assertIn("&#39;" * 49 + "\n</pre>", html)
            self.assertIn("&lt;" * 506, html)
            self.assertIn("<dt>Chip read</dt><dd>" + "&gt;" * 90 + "</dd>", html)
            self.assertIn("<dt>Update consent</dt><dd>" + "&gt;" * 90 + "</dd>", html)
            self.assertEqual(SwitchForm(html).rootfs_tokens, [token, token])
            self.assertEqual(request(port, "GET", "/api/status")[0], 200)

    def test_safe_boot_requires_persistent_mode(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("held", "")
        before = snapshot(self.rootfs)
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for mode in (None, "clean\n", "persistent", "Persistent\n", ""):
                with self.subTest(mode=mode):
                    (self.rootfs / "mode").unlink(missing_ok=True)
                    if mode is not None:
                        self.write_rootfs("mode", mode)
                    result = self.rootfs_post(port, cookie, token, {"action": "safe"})
                    self.assertEqual(result[0], 409, result)
                    self.assertIn("Safe boot only applies in persistent mode", result[2])
                    self.assertEqual(self.media_files(), {"switcher.auth"})
                    self.assertEqual(self.reboot_skips(), 0)
            # The same request is accepted once the mode is persistent.
            self.write_rootfs("mode", "persistent\n")
            self.assertEqual(self.rootfs_post(port, cookie, token, {"action": "safe"})[0], 200)
            self.assertEqual((self.media / "rootfs.safe").read_bytes(), b"safe\n")
        (self.rootfs / "mode").unlink()
        self.assertEqual(snapshot(self.rootfs), before)

    def restart_post(self, port, cookie, token, fields=None, **headers):
        return self.rootfs_post(port, cookie, token, {"action": "restart", **(fields or {})}, **headers)

    def test_restart_button_is_shown_to_signed_in_sessions_only(self):
        self.configure_password(OLD_PASSWORD)
        for usb in (True, False):
            self.use_usb(usb)
            with self.subTest(usb=usb), self.server() as port:
                for headers in ({}, {"Cookie": "tc002=" + "0" * 64}):
                    html = request(port, "GET", "/", **headers)[2]
                    self.assertNotIn("Restart clock", html)
                    self.assertNotIn('value="restart"', html)
                cookie, token, html = self.signed_in_page(port)
                form = SwitchForm(html)
                self.assertEqual(len(form.restart_forms), 1)
                restart = form.restart_forms[0]
                self.assertEqual(restart["token"], token)
                self.assertEqual(restart["buttons"], [("action", "restart")])
                self.assertTrue(restart["titles"]["restart"])
                self.assertIn(">Restart clock</button>", html)
                # The extra /rootfs form does not disturb the /switch tokens or portal forms.
                self.assertEqual(form.tokens, [token])
                self.assertNotIn("restart", [v for _, v in form.rootfs_buttons])
                self.assertEqual(len(form.rootfs_forms), 2 if usb else 0)
                self.assertLess(html.index("/switch"), html.index('value="restart"'))

    def test_restart_post_writes_only_switcher_log_in_both_modes(self):
        self.configure_password(OLD_PASSWORD)
        self.write_rootfs("mode", "persistent\n")
        self.boot_mode.write_bytes(b"usb\n")
        for usb in (True, False):
            for accept in (None, "application/json"):
                self.use_usb(usb)
                self.write_rootfs("mode", "persistent\n")
                self.write_rootfs("held", "")
                before = snapshot(self.rootfs)
                for path in self.media.iterdir():
                    if path.name not in ("switcher.auth", "boot.mode"):
                        path.unlink()
                with self.subTest(usb=usb, accept=accept), self.server() as port:
                    cookie, token = self.login(port, OLD_PASSWORD)
                    headers = {"Accept": accept} if accept else {}
                    status, response_headers, body = self.restart_post(port, cookie, token, **headers)
                    self.assertEqual(status, 200, body)
                    if accept:
                        self.assertEqual(json.loads(body), {"rebooting": True})
                        self.assertTrue(response_headers["Content-Type"].startswith("application/json"))
                    else:
                        self.assertIn("Restarting the clock.", body)
                    self.assertEqual(self.reboot_skips(), 1)
                self.assertEqual((self.media / "switcher.log").read_bytes(), b"restart\n")
                self.assertEqual(self.media_files(), {"switcher.auth", "boot.mode", "switcher.log"})
                self.assertEqual(self.boot_mode.read_bytes(), b"usb\n")
                self.assertEqual(snapshot(self.rootfs), before)

    def test_restart_post_leaves_boot_mode_absent(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb(False)
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            self.assertEqual(self.restart_post(port, cookie, token)[0], 200)
        self.assertFalse(self.boot_mode.exists())
        self.assertEqual(self.media_files(), {"switcher.auth", "switcher.log"})

    def test_restart_requires_session_token_and_origin(self):
        self.configure_password(OLD_PASSWORD)
        for usb in (True, False):
            self.use_usb(usb)
            (self.media / "switcher.log").unlink(missing_ok=True)
            with self.subTest(usb=usb), self.server() as port:
                cookie, token = self.login(port, OLD_PASSWORD)
                form = {"action": "restart", "token": token}
                self.assertEqual(request(port, "POST", "/rootfs", form)[0], 403)
                self.assertEqual(request(port, "POST", "/rootfs", {"action": "restart"},
                                         Cookie=cookie)[0], 403)
                for bad in ("wrong", token[:-1], token[:-1] + ("0" if token[-1] != "0" else "1"), ""):
                    self.assertEqual(request(port, "POST", "/rootfs", {**form, "token": bad},
                                             Cookie=cookie)[0], 403, bad)
                self.assertEqual(request(port, "POST", "/rootfs", form, Cookie=cookie,
                                         Origin="http://example.invalid")[0], 403)
                encoded = urlencode(form)
                raw = (
                    f"POST /rootfs HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nCookie: {cookie}\r\n"
                    f"Content-Type: application/x-www-form-urlencoded\r\n"
                    f"Content-Length: {len(encoded)}\r\nConnection: close\r\n\r\n{encoded}"
                ).encode()
                with socket.create_connection(("127.0.0.1", port), timeout=HTTP_IO_TIMEOUT) as sock:
                    sock.sendall(raw)
                    response = http.client.HTTPResponse(sock)
                    response.begin()
                    self.assertEqual(response.status, 403, response.read())
                self.assertEqual(self.media_files(), {"switcher.auth"})
                self.assertEqual(self.reboot_skips(), 0)
                self.assertEqual(request(port, "POST", "/rootfs", form, Cookie=cookie)[0], 200)

    def test_restart_with_extra_fields_is_rejected(self):
        self.configure_password(OLD_PASSWORD)
        for usb in (True, False):
            self.use_usb(usb)
            with self.subTest(usb=usb), self.server() as port:
                cookie, token = self.login(port, OLD_PASSWORD)
                for extra in ({"mode": "stock"}, {"mode": "usb"}, {"app": "awtrix"},
                              {"password": OLD_PASSWORD}, {"confirm": "RESET"}, {"confirm": ""},
                              {"mode": "usb", "app": "awtrix", "confirm": "RESET"}):
                    with self.subTest(extra=extra):
                        result = self.restart_post(port, cookie, token, extra)
                        self.assertEqual(result[0], 400, result)
                self.assertEqual(self.media_files(), {"switcher.auth"})
                self.assertFalse(self.boot_mode.exists())
                self.assertEqual(self.reboot_skips(), 0)

    def test_restart_does_not_modify_rootfs_directory(self):
        self.configure_password(OLD_PASSWORD)
        self.use_usb()
        self.write_rootfs("mode", "persistent\n")
        self.write_rootfs("status", "ok\n")
        self.write_rootfs("held", "")
        self.write_rootfs("shadowed/3/list", "a\n")
        before = snapshot(self.rootfs)
        with self.server() as port:
            cookie, token = self.login(port, OLD_PASSWORD)
            for fields in ({}, {"mode": "stock"}, {"confirm": "RESET"}):
                self.restart_post(port, cookie, token, fields)
        self.assertEqual(snapshot(self.rootfs), before)
        self.assertFalse(self.boot_mode.exists())


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    args, test_args = parser.parse_known_args()
    BINARY = str(args.binary.resolve(strict=True))
    unittest.main(argv=[__file__, *test_args])
