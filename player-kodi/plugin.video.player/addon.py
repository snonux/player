"""One Kodi video add-on entry point for mixed Player libraries."""
import sys
import uuid
from urllib.parse import parse_qsl, urlencode

import xbmc
import xbmcaddon
import xbmcgui
import xbmcplugin
import xbmcvfs

from player import Player, PlayerError, load_servers, origin, save_servers

BASE = "plugin://plugin.video.player/"
HANDLE = int(sys.argv[1])
PROFILE = xbmcvfs.translatePath(xbmcaddon.Addon().getAddonInfo("profile"))
DIALOG = xbmcgui.Dialog()
PAGE = 60


def link(action, **params):
    return BASE + "?" + urlencode(dict(action=action, **params))


def row(label, action, folder=True, **params):
    item = xbmcgui.ListItem(label=label, offscreen=True)
    xbmcplugin.addDirectoryItem(HANDLE, link(action, **params), item, folder)


def add_server(servers):
    name = DIALOG.input("Server name").strip()
    if not name:
        return
    if any(s["name"].casefold() == name.casefold() for s in servers.values()):
        raise PlayerError("Choose a different name for this server.")
    address = DIALOG.input("Player hostname or HTTPS address").strip()
    if not address:
        return
    address = origin(address)
    user = DIALOG.input("Username on " + address).strip()
    if not user:
        return
    password = DIALOG.input("Password on " + address, option=xbmcgui.ALPHANUM_HIDE_INPUT)
    if not password:
        return
    client = Player(address)
    token = client.sign_in(user, password, name)
    servers[uuid.uuid4().hex] = {"name": name, "address": address, "token": token}
    try:
        save_servers(PROFILE, servers)
    except OSError:
        client.revoke()
        raise
    xbmc.executebuiltin("Container.Refresh")


def manage(servers):
    keys = list(servers)
    labels = [s["name"] + "  ·  " + s["address"] for s in servers.values()]
    choice = DIALOG.select("Manage servers", labels)
    if choice < 0:
        return
    key = keys[choice]
    server = servers[key]
    if not DIALOG.yesno("Remove server?", "Remove " + server["name"] +
                        " from Kodi and revoke its API token?"):
        return
    try:
        Player(server["address"], server["token"]).revoke()
    except PlayerError:
        if not DIALOG.yesno("Couldn't revoke token",
                            "Remove locally? Revoke the Kodi token in Player settings."):
            return
    del servers[key]
    save_servers(PROFILE, servers)
    xbmc.executebuiltin("Container.Refresh")


def media_rows(key, items):
    for media in items:
        kind = media["type"]
        label = media["file_name"]
        item = xbmcgui.ListItem(label=label, offscreen=True)
        args = {"server": key, "id": media["id"]}
        if kind == "image":
            url = link("picture", **args)
            icon = "DefaultPicture.png"
        else:
            position = int(media.get("position_seconds") or 0)
            if position > 0:
                args["start"] = position
                args["duration"] = int(media["duration"])
                minutes, seconds = divmod(position, 60)
                item.setLabel(f"{label}  ·  {minutes}:{seconds:02d}")
            url = link("play", compat=int(media.get("transcoded", False)), **args)
            item.setProperty("IsPlayable", "true")
            audio = kind == "audio"
            icon = "DefaultAudio.png" if audio else "DefaultVideo.png"
            tag = item.getMusicInfoTag() if audio else item.getVideoInfoTag()
            tag.setTitle(label)
            if media.get("duration"):
                tag.setDuration(int(media["duration"]))
        item.setArt({"icon": icon})
        xbmcplugin.addDirectoryItem(HANDLE, url, item, False)


def library(client, key, action, params):
    if action == "library":
        sets = client.request("sets")
        row("Continue playing", "continue", server=key)
        row("Search", "search", False, server=key)
        row("Favourites", "list", server=key, favorites=1)
        for label, kind in (("Videos", "video"), ("Music and audio", "audio"),
                            ("Pictures", "image")):
            row(label, "list", server=key, type=kind)
        for group in sets:
            if not group.get("hidden"):
                row("Set · " + group["name"], "browse", server=key, id=group["id"])
    elif action == "continue":
        items = client.request("in-progress")
        media_rows(key, items)
        if not items:
            DIALOG.notification("Player", "No saved positions on this server.")
    elif action == "browse":
        parent = params.get("parent", "")
        set_id = int(params["id"])
        result = client.request(f"sets/{set_id}/browse", parent=parent, sort="name")
        for folder in result["folders"]:
            name = folder["name"]
            path = parent + "/" + name if parent else name
            row(name, "browse", server=key, id=set_id, parent=path)
        media_rows(key, result["media"])
        if not result["folders"] and not result["media"]:
            DIALOG.notification("Player", "This folder is empty.")
    elif action == "list":
        filters = {k: params[k] for k in ("type", "search", "favorites") if k in params}
        offset = int(params.get("offset", 0))
        result = client.request("media", sort="name", limit=PAGE + 1, offset=offset, **filters)
        media_rows(key, result[:PAGE])
        if len(result) > PAGE:
            row("Next page", "list", server=key, offset=offset + PAGE, **filters)
        if not result:
            DIALOG.notification("Player", "No matching items.")
    else:
        raise PlayerError("Unknown folder. Open Player again.")


def run(params):
    servers = load_servers(PROFILE)
    action = params.get("action", "home")
    if action == "add":
        return add_server(servers)
    if action == "manage":
        return manage(servers)
    if action == "home":
        for key, server in servers.items():
            row(server["name"], "library", server=key)
        row("Add server", "add", False)
        if servers:
            row("Manage servers", "manage", False)
    else:
        key = params.get("server")
        if key not in servers:
            raise PlayerError("Server removed. Open Player again.")
        server = servers[key]
        client = Player(server["address"], server["token"])
        if action == "search":
            query = DIALOG.input("Search " + server["name"]).strip()
            if query:
                url = link("list", server=key, search=query)
                xbmc.executebuiltin("Container.Update(" + url + ")")
            return
        if action == "picture":
            url, _ = client.stream(params["id"])
            xbmc.executebuiltin("ShowPicture(" + url + ")")
            return
        if action == "play":
            url, mime = client.stream(params["id"], params.get("compat") == "1")
            item = xbmcgui.ListItem(path=url, offscreen=True)
            if "start" in params:
                item.getVideoInfoTag().setResumePoint(float(params["start"]), float(params["duration"]))
            item.setMimeType(mime)
            item.setContentLookup(False)
            xbmcplugin.setResolvedUrl(HANDLE, True, item)
            return
        xbmcplugin.setPluginCategory(HANDLE, server["name"])
        library(client, key, action, params)
    xbmcplugin.endOfDirectory(HANDLE, cacheToDisc=False)


if __name__ == "__main__":
    arguments = dict(parse_qsl(sys.argv[2].lstrip("?")))
    try:
        run(arguments)
    except (PlayerError, OSError, ValueError, TypeError, KeyError) as error:
        if HANDLE >= 0:
            if arguments.get("action") == "play":
                xbmcplugin.setResolvedUrl(HANDLE, False, xbmcgui.ListItem())
            else:
                xbmcplugin.endOfDirectory(HANDLE, succeeded=False)
        message = str(error) if isinstance(error, PlayerError) else "Check the server or Kodi profile."
        DIALOG.ok("Player", message)
