# Player for Kodi 21

[Install on OSMC / Vero 4K](../doc/vero-4k.md). The add-on uses the
standard Python library and Kodi's bundled Python API. It requires Player's
v1 server identity, token, browsing, progress and cast endpoints.

From this directory, build and run the offline tests with

```sh
python3 package.py
python3 -m unittest discover -s tests
```

The generated ZIP contains only the runtime files under
`plugin.video.player/`. Its version comes from `addon.xml`.

## Desktop Kodi end-to-end check

Use an isolated, idle Kodi 21 profile with the Estuary skin, parent folder
items enabled, and the ZIP installed. Add a server through the UI. The
test drives the window, plays real media and stops playback. Use a
test machine or container where the Kodi JSON-RPC endpoint is available
without credentials at `http://127.0.0.1:8080/jsonrpc`. Keep that endpoint
isolated from the network. The Vero does not need remote control enabled
to use the add-on.

```sh
python3 tests/kodi_e2e.py 'Player'
```

Pass the display name entered in Kodi. The test expects at least one set,
a playable video and audio track longer than 10 seconds at the start of
each category, and a picture. It checks server selection, pagination where
available, remote selection, playback clocks, pause, seek, resume, stop
and the Kodi picture viewer. It makes no Player library changes. Run it
again with another server name to test the second connection.

For the other journeys use a disposable Player instance with a nested
folder, an AVI requiring compatibility conversion, a favourite and
saved positions. Check the following with the remote.

- Cancel Add server and try a duplicate name, HTTP address and wrong password.
  The list should stay unchanged. Add the second server with valid credentials.
- Browse a folder containing spaces and an ampersand. Search for a filename,
  try an empty result, and play a favourite. Check that the AVI plays.
- Resume both an audiobook and a video. Compare the playback clocks with
  the saved positions. Kodi may prompt to resume when replaying an item.
- Cancel removal, then confirm removal. Verify the corresponding token is
  revoked and the first server remains usable. Repeat after revoking the
  second token from the web UI to exercise local removal.
