"""Player API and Kodi profile storage. Uses only Python's standard library."""
import json
import os
import re
import tempfile
from contextlib import suppress
from http.client import HTTPException
from http.cookiejar import CookieJar
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import urlencode, urlsplit
from urllib.request import HTTPCookieProcessor, HTTPRedirectHandler, Request, build_opener


class PlayerError(Exception):
    """Safe to show on the TV. Never include request URLs or response bodies."""


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None  # The configured origin alone may receive credentials.


def origin(address):
    address = address.strip().rstrip("/")
    if "://" not in address:
        address = "https://" + address
    try:
        parts = urlsplit(address)
        if (parts.scheme == "https" and parts.hostname and not parts.path
                and re.fullmatch(r"[a-zA-Z0-9._-]+(:[0-9]+)?", parts.netloc)
                and parts.port != 0 and not parts.query and not parts.fragment):
            return "https://" + parts.netloc
    except ValueError:
        pass
    raise PlayerError("Enter an HTTPS server name, optionally with a port.")


class Player:
    def __init__(self, address, token=None):
        self.base = origin(address)
        self.token = token
        self.http = build_opener(NoRedirect(), HTTPCookieProcessor(CookieJar()))

    def request(self, path, method="GET", body=None, **query):
        url = self.base + "/api/v1/" + path
        if query:
            url += "?" + urlencode(query)
        headers = {"Accept": "application/json"}
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        request = Request(url, data, headers, method=method)
        try:
            with self.http.open(request, timeout=25) as response:
                raw = response.read()
                return json.loads(raw) if raw else None
        except HTTPError as exc:
            exc.close()
            if exc.code == 401:
                if path == "auth/login":
                    raise PlayerError("Check your username and password.") from None
                raise PlayerError("Remove this server in Manage servers, then add it again.") from None
            if exc.code == 403:
                raise PlayerError("This account does not have access.") from None
            if exc.code == 404:
                raise PlayerError("Check the server address or refresh the folder.") from None
            raise PlayerError(f"Server returned HTTP {exc.code}. Try again.") from None
        except (HTTPException, OSError):
            raise PlayerError("Connection failed. Check the network and HTTPS certificate.") from None
        except ValueError:
            raise PlayerError("Unexpected response. Check the Player server address.") from None

    def sign_in(self, username, password, label, days=365):
        # A powered-off deployment can serve an HTML page with status 200.
        identity = self.request("server-identity")
        if not isinstance(identity, dict) or not identity.get("server_id"):
            raise PlayerError("This address did not respond as a Player server.")
        self.request("auth/login", "POST", {"username": username, "password": password})
        try:
            result = self.request("auth/tokens", "POST", {
                "name": "Kodi - " + label, "expires_in_days": days,
            })
        finally:
            with suppress(PlayerError):
                self.request("logout", "POST")
        if not isinstance(result, dict) or not result.get("token"):
            raise PlayerError("Player did not issue an API token.")
        self.token = result["token"]
        return self.token

    def revoke(self):
        self.request("auth/tokens/current", "DELETE")

    def stream(self, media_id, compat=False):
        result = self.request(f"media/{int(media_id)}/cast", "POST")
        ticket = result["ticket"]
        if not re.fullmatch(r"[a-zA-Z0-9_-]+", ticket):
            raise PlayerError("Invalid playback ticket.")
        rendition = "compat" if compat else "stream"
        return (f"{self.base}/cast/{ticket}/{rendition}",
                result[rendition + "_content_type"])


def load_servers(profile):
    try:
        servers = json.loads((Path(profile) / "servers.json").read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    if not isinstance(servers, dict) or any(
        not isinstance(server, dict) or not all(
            isinstance(server.get(field), str) and server[field]
            for field in ("name", "address", "token")
        ) for server in servers.values()
    ):
        raise PlayerError("Invalid server configuration.")
    return servers


def save_servers(profile, servers):
    directory = Path(profile)
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    tmp = tempfile.NamedTemporaryFile(mode="w", dir=directory, delete=False)
    try:
        with tmp:
            json.dump(servers, tmp)
        os.replace(tmp.name, directory / "servers.json")
    finally:
        with suppress(FileNotFoundError):
            os.unlink(tmp.name)
