# Player on the OSMC Vero 4K and 4K+

Player is a Kodi video add-on. Open it from **Video add-ons** for videos,
audio, and pictures. It works with multiple independent Player accounts.
Kodi handles playback and the TV remote.

## Before you start

- Check **Settings → System information** for Kodi 21 (Omega). This is the
  target version. The ZIP was tested with desktop Kodi 21.2. Testing on
  Vero hardware is still pending. OSMC has [ended support for these
  devices](https://osmc.tv/2025/02/announcing-end-of-support-for-vero-4k-and-4k/).
- Use the LAN address if the Vero has [LAN access](#lan-access) and trusts
  the f3s CA. Otherwise use the public address. The server must be running.
  Use an account with access to the sets you want on the TV. Anyone using
  the same Kodi profile can browse its configured accounts.
- A USB keyboard makes the initial sign-in easier. The remote also works
  with Kodi's on-screen keyboard.

## Build and copy the ZIP

On a computer with Python 3 and a checkout of this repository, run from
the repository root

```sh
python3 player-kodi/package.py
```

Copy the printed ZIP (initially `player-kodi/plugin.video.player-0.1.0.zip`)
to a USB stick and plug it into the Vero. Keep the ZIP intact. Alternatively,
if SSH is enabled on OSMC, replace `vero-hostname` below with the device's
hostname or IP address and copy it to the OSMC home folder.

```sh
scp player-kodi/plugin.video.player-0.1.0.zip osmc@vero-hostname:/home/osmc/
```

## Install on the TV

1. Open **Settings → System → Add-ons**. Temporarily enable **Unknown
   sources** and acknowledge Kodi's warning.
2. Open **Add-ons → Add-on browser** (the open box icon) and choose
   **Install from zip file**. On some skins this is under **Settings →
   Add-on browser**. See [Kodi's installation guide](https://kodi.wiki/view/Add-on_manager#How_to_install_from_a_ZIP_file).
3. Choose the USB stick or **Home folder** and select the ZIP. Wait for
   **Player add-on installed**. Turn **Unknown sources** off again.
4. Open **Add-ons → Video add-ons → Player → Add server**. Enter a display
   name, hostname, username, and password. Check the hostname on the
   password prompt. The add-on uses HTTPS and checks the Player identity
   endpoint before logging in.
5. Choose the new server. For a second account, go back to the Player
   home screen and repeat **Add server** with a distinct name.

| Display name | Public hostname | LAN hostname |
| --- | --- | --- |
| Player | `player.f3s.buetow.org` | `player.f3s.lan.buetow.org` |
| XPlayer | `xplayer.f3s.buetow.org` | `xplayer.f3s.lan.buetow.org` |

Enter only the hostname, optionally with `https://` and a port. Use the
root address without an API suffix. Each entry has its own token. The
add-on always streams through the configured hostname.

## Try it with the remote

- Open **Set · …** to browse folders. **Videos**, **Music and audio** and
  **Pictures** list items across accessible sets. **Next page** loads more.
- **Search** matches names and paths. **Favourites** lists the account's
  existing favourites. Hidden sets are omitted from the set list. They can
  still appear in search and media categories.
- Select an item to play it. Try pause, seek and resume. Press **Back**
  to close a picture. Use Kodi's **Stop** control to end playback.
- **Continue playing** starts from positions already saved on Player.
  This version leaves the server's progress and favourites unchanged.
- For a second server, check that its sets appear separately. Go back
  and confirm the first server still plays.

## LAN access

Both LAN hostnames point to the CARP virtual IP `10.20.0.138`, shared by
f0 and f1. Use the hostnames in Kodi so Traefik can select the right service
and Kodi can verify the HTTPS certificate. The addresses stay the same
when the active f-host changes.

The current f3s network policy restricts LAN access to the lab and
authorised WireGuard clients. Ordinary home Wi-Fi can resolve the names
without being able to reach them. The Vero needs an allowed route and
must trust the f3s CA. There is no automatic fallback between addresses.

For a Vero with an allowed route, obtain the trusted public CA certificate
from the f3s administrator. The homelab config repository documents
`just export-ca` under `f3s/cert-manager/`. Verify the certificate with
the administrator before trusting it. Copy only the CA certificate.

```sh
scp /tmp/f3s-lan-ca.crt osmc@vero-hostname:/home/osmc/
ssh osmc@vero-hostname
sudo install -m 0644 /home/osmc/f3s-lan-ca.crt /usr/local/share/ca-certificates/f3s-lan-ca.crt
sudo update-ca-certificates
curl -fsS https://player.f3s.lan.buetow.org/api/v1/server-identity
curl -fsS https://xplayer.f3s.lan.buetow.org/api/v1/server-identity
```

Expect a different `server_id` for each server. Restart Kodi and use
**Add server** for **Player LAN** and **XPlayer LAN** with the corresponding
LAN hostnames above. If HTTPS fails, check the device clock, route,
CA and hostname. Keep certificate verification enabled.

## Maintenance and troubleshooting

- A page saying **Server turned off** means the public frontend is up
  while Player is unavailable. Wait for the backend before signing in.
- If the server refuses access, check permissions in Player. For expired
  credentials use **Manage servers** to remove the entry, then add it again.
- The add-on exchanges the password for a 365-day API token and closes
  the login session. It stores tokens in the Kodi profile's
  `addon_data/plugin.video.player/servers.json`. Treat profile backups
  as private. Native playback uses a temporary per-item URL. Kodi logs
  may contain those URLs and media details, so redact them before sharing.
- **Manage servers** asks for confirmation and revokes that entry's token.
  If removal happens offline, revoke **Kodi - display name** manually
  under **Settings → Account → API Tokens** in Player. Do the same for
  a lost device. Remove entries before uninstalling.
- To update, build a fresh ZIP and repeat the install steps. Local ZIP
  installs require manual updates. If playback fails only for a particular
  file, try another item and check the server's compatibility conversion.
