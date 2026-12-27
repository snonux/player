"""Drive a dedicated, local Kodi 21 instance with an already configured Player account."""
import argparse
import json
import time
from urllib.parse import parse_qs, urlsplit
from urllib.request import Request, urlopen

ROOT = "plugin://plugin.video.player/"


def rpc(method, **params):
    payload = {"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
    req = Request("http://127.0.0.1:8080/jsonrpc", json.dumps(payload).encode(),
                  {"Content-Type": "application/json"})
    with urlopen(req, timeout=60) as response:
        result = json.load(response)
    if "error" in result:
        raise RuntimeError(f"{method} failed: {result['error']['code']}")
    return result["result"]


def wait(description, condition, timeout=30):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = condition()
        if value:
            return value
        time.sleep(0.2)
    raise RuntimeError("Timed out waiting for " + description)


def listing(url):
    items = rpc("Files.GetDirectory", directory=url).get("files", [])
    for item in items:
        assert item["file"].startswith(ROOT) and "pt_" not in item["file"]
    return items


def query(item):
    return {k: v[0] for k, v in parse_qs(urlsplit(item["file"]).query).items()}


def label(key):
    return rpc("XBMC.GetInfoLabels", labels=[key])[key]


def select(folder, item):
    # Re-enter Videos from another window to avoid a cached selection.
    def open_browser():
        rpc("GUI.ActivateWindow", window="addonbrowser")
        time.sleep(0.5)
        return rpc("GUI.GetProperties", properties=["currentwindow"])["currentwindow"]["id"] == 10040

    wait("idle Kodi window", open_browser)
    rpc("GUI.ActivateWindow", window="videos", parameters=[folder, "return"])
    wait("folder", lambda: label("Container.FolderPath") == folder
         and int(label("Container.NumItems") or 0) > 0)
    time.sleep(0.7)
    rpc("Input.ExecuteAction", action="firstpage")
    time.sleep(0.4)
    for _ in range(int(label("Container.NumItems")) + 1):
        if label("ListItem.FolderPath") == item["file"]:
            rpc("Input.Select")
            return
        rpc("Input.Down")
        time.sleep(0.2)
    raise RuntimeError("Item missing from Kodi window")


def active():
    return rpc("Player.GetActivePlayers")


def playback(folder, item, kind):
    select(folder, item)
    expected = "picture" if kind == "image" else kind
    player = wait(expected, lambda: next((p for p in active() if p["type"] == expected), None))
    pid = player["playerid"]

    def props():
        return rpc("Player.GetProperties", playerid=pid,
                   properties=["speed", "time", "percentage", "canseek"])

    def elapsed():
        t = props()["time"]
        return 3600 * t["hours"] + 60 * t["minutes"] + t["seconds"]

    try:
        if kind == "image":
            time.sleep(1)
            assert player in active()
        else:
            start = int(query(item).get("start", 0))
            wait("playback clock", lambda: elapsed() >= start + 1)
            assert elapsed() < start + 10
            assert props()["canseek"]
            rpc("Player.PlayPause", playerid=pid, play=False)
            wait("pause", lambda: props()["speed"] == 0)
            rpc("Player.Seek", playerid=pid, value={"percentage": 25.0})
            rpc("Player.PlayPause", playerid=pid, play=True)
            wait("seek", lambda: 23 <= props()["percentage"] < 35)
            position = elapsed()
            wait("resume", lambda: elapsed() > position)
    finally:
        if kind == "image":
            rpc("Input.Back")
        else:
            rpc("Player.Stop", playerid=pid)
        wait("stop", lambda: not active())
        time.sleep(0.6)
    print("PASS", kind, query(item).get("start", "from start"), flush=True)


def check(name):
    if active():
        raise RuntimeError("Use an idle test instance of Kodi")
    server = next(i for i in listing(ROOT) if i["label"] == name)
    library = listing(server["file"])
    key = query(server)["server"]
    assert all(query(i)["server"] == key for i in library)
    assert any(query(i)["action"] == "browse" for i in library)
    for kind in ("video", "audio", "image"):
        folder = next(i["file"] for i in library if query(i).get("type") == kind)
        items = listing(folder)
        assert all(query(i)["server"] == key for i in items)
        if "offset" in query(items[-1]):
            second = listing(items[-1]["file"])
            assert second and {i["file"] for i in items}.isdisjoint(i["file"] for i in second)
            print("PASS", kind, "pagination", flush=True)
        playback(folder, items[0], kind)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("server", help="Display name of server in Kodi")
    check(parser.parse_args().server)
