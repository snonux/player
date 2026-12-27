import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock
from urllib.error import HTTPError

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "plugin.video.player"))
from player import Player, PlayerError, load_servers, origin, save_servers


class PlayerTests(unittest.TestCase):
    def setUp(self):
        self.client = Player("player.example.org")
        self.client.http = Mock()

    def respond(self, *values):
        self.client.http.open.side_effect = [
            io.BytesIO(json.dumps(value).encode()) for value in values
        ]

    def test_https_origins(self):
        self.assertEqual(origin(" player.example.org:443/ "), "https://player.example.org:443")
        for value in ("http://example.org", "https://a@b", "a/path", "a?url=b", "a#b",
                      "a:99999", "a|b", "a),Quit(", ""):
            with self.subTest(value=value), self.assertRaises(PlayerError):
                origin(value)

    def test_offline_page_stops_login_before_credentials(self):
        self.client.http.open.return_value = io.BytesIO(b"<title>Server turned off</title>")
        with self.assertRaises(PlayerError):
            self.client.sign_in("user", "password", "Kodi")
        self.client.http.open.assert_called_once()
        req = self.client.http.open.call_args.args[0]
        self.assertIsNone(req.data)
        self.assertNotIn("Authorization", req.headers)

    def test_token_lifecycle(self):
        self.respond({"server_id": "id"}, {}, {"token": "test-token"}, None, None)
        self.client.sign_in("username", "password", "TV")
        self.client.revoke()
        identity, login, issue, logout, revoke = [
            call.args[0] for call in self.client.http.open.call_args_list
        ]
        self.assertEqual(identity.method, "GET")
        self.assertEqual(json.loads(login.data)["password"], "password")
        self.assertEqual(json.loads(issue.data), {"name": "Kodi - TV", "expires_in_days": 365})
        self.assertTrue(logout.full_url.endswith("/logout"))
        self.assertTrue(revoke.full_url.endswith("/tokens/current"))
        self.assertEqual(revoke.method, "DELETE")
        self.assertEqual(revoke.headers["Authorization"], "Bearer test-token")

    def test_profile_and_stream_isolation(self):
        servers = {key: {"name": key, "address": key + ".example.org", "token": "secret-" + key}
                   for key in ("first", "second")}
        with tempfile.TemporaryDirectory() as profile:
            self.assertEqual(load_servers(profile), {})
            save_servers(profile, servers)
            self.assertEqual(load_servers(profile), servers)
            self.assertEqual((Path(profile) / "servers.json").stat().st_mode & 0o077, 0)
            for key, entry in load_servers(profile).items():
                client = Player(entry["address"], entry["token"])
                client.http = self.client.http
                self.respond({"ticket": "test_ticket", "stream_content_type": "audio/flac",
                              "compat_content_type": "audio/mp4"})
                compat = key == "second"
                url, mime = client.stream(7, compat)
                req = client.http.open.call_args.args[0]
                self.assertEqual(req.headers["Authorization"], "Bearer secret-" + key)
                self.assertEqual(req.full_url, client.base + "/api/v1/media/7/cast")
                self.assertEqual(url, client.base + "/cast/test_ticket/" +
                                 ("compat" if compat else "stream"))
                self.assertEqual(mime, "audio/mp4" if compat else "audio/flac")

    def test_untrusted_ticket(self):
        self.respond({"ticket": "../a),Quit("})
        with self.assertRaises(PlayerError):
            self.client.stream(1)

    def test_errors_hide_server_data(self):
        for status in (401, 403, 404, 500):
            self.client.http.open.side_effect = HTTPError("private", status, "private", {}, None)
            with self.assertRaises(PlayerError) as raised:
                self.client.request("sets")
            self.assertNotIn("private", str(raised.exception))
