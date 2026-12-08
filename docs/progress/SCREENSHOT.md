# Screenshot tool (`tv_screenshot`)

Status: implemented and tested against fakes; **not yet tried on a real TV**. Branch `screenshot`.

## What it does

`tv_screenshot {tv?}` returns the picture of the TV's screen as an MCP image plus one sentence, read-only. Behaviour,
failures and limits: [docs/families/lg-webos.md](../families/lg-webos.md#screenshots). Main use: seeing a PlayStation on
an HDMI input, including apps that are black over Remote Play. A black or refused picture is an expected answer there:
the tool says which it is.

## The call

- **SSAP request:** `ssap://tv/executeOneShot` (the luna service behind it is `com.webos.service.tv.capture`, renamed
  `com.webos.service.capture` on some firmware; the calls take the same arguments).
- **Payload:** `{"path": "/tmp/….jpg", "method": "DISPLAY", "format": "JPG", "width": 960, "height": 540}`.
  - `method`: `DISPLAY` (the screen as composed), `SCREEN_WITH_SOURCE_VIDEO`, `VIDEO`, `GRAPHIC`, `SOURCE`;
    `format`: `BMP`, `JPG`, `PNG`, `RGB`, `RGBA`, `YUV422`.
  - `width`/`height` are **required on webOS 4.10** (`CAPTURE_ERROR_03: Specified size is out of range` without
    them); 960x540, 1280x720 and 1920x1080 worked; the default size is 960x540.
- **Reply:** `{"returnValue": true, "imageUri": "…"}`; the luna call answers with `capturedWidth`/`capturedHeight` of 0
  while the file is valid.
- **Fetching it:** `http://<tv>:3000/…` on older firmware; on webOS 25 `https://<tv>:3001/resources/<id>/capture.jpg`
  with a self-signed certificate. The `imageUri` often names `localhost` or the TV's own name, so the host is replaced
  with the TV's address and the port and path are kept; a client that sees the other port fail tries the other one.
  A 960x540 JPEG is about 80 KB; one capture takes about 0.3 s (3 to 3.5 per second).
- **Permission:** no source names one. See below.

## Permissions and re-pairing

- No source documents which manifest permission `executeOneShot` needs. LG does not document the call at all.
- The manifest homie-tv registers with is aiowebostv's. It already lists `CONTROL_TV_SCREEN` and `CONTROL_DISPLAY`.
  glowcast (an LG G3) reuses Home Assistant's own `webostv` pairing and takes screenshots "without a prompt on the TV",
  so a pairing under this manifest is enough where the call works. **The manifest is unchanged.**
- A TV answering `401 insufficient permissions` is reported as common on **webOS 6 and newer**, not on webOS 4.10; whether
  that is a permission or a firmware lock is not documented. The tool says: re-pair the TV in the admin to allow
  screenshots; some newer firmware blocks the call altogether.
- A re-pair under the same manifest issues the same permissions, so it only helps if the first pairing was granted
  less. Note that `tv_pair` with a key the TV still knows is confirmed at once, with no new prompt: a real re-pair
  means `tv_remove`, `tv_add` and pairing again.
- webOS 25/26 reports: screenshots still work on webOS 26 (couch-tv #61).

## Limits seen in the sources

- A flat black frame is how a withheld video plane shows (kiwaili's integration calls it `protected`, and then tries
  `SCREEN_WITH_SOURCE_VIDEO`, `VIDEO`, `SOURCE`, `BLENDED`). The tool tries `DISPLAY`, `SCREEN_WITH_SOURCE_VIDEO`,
  `VIDEO`, `SOURCE`, and returns the first frame with something in it.
- Glasshouse (G3, webOS 9.2.2): a `DISPLAY` capture does **not** include an HDMI app's picture, but includes an HDMI
  input or IPTV stream played inside a web page; a `DISPLAY` capture showed the receiver's logo while a PS5 was "On"
  (the picture does not prove the console's power state).
- HDCP itself is a property of the HDMI link (the PS5 can be switched to HDCP 1.4 or off; capture cards need that,
  per Elgato's guide). No source says whether webOS's capture honours HDCP on its own; this is what the live run is
  for.
- The TV must be on (a capture from standby is refused or the TV is unreachable).
- The capture group of the luna service is private (`capture.client`): outside Developer Mode, SSAP is the way in.

## What needs a live check (the owner's TV: LG webOS 3.9.3, 2017)

1. Does `tv/executeOneShot` exist on webOS 3.x (a 404 → the tool says no screenshot call)? Does it take the 960x540
   size? Does the unsized retry matter?
2. Is the picture on `http://<tv>:3000/…` (expected on this firmware) or another port?
3. Permission: does the existing pairing allow it, or is it `401`?
4. TV on live TV or a plain HDMI source (a laptop): a normal picture, to prove the path works end to end.
5. The PlayStation on HDMI: the home screen, a game, then YouTube and Netflix: which methods give a picture, which
   black? Which one wins (`method` in the result)?

Run: `HOMIE_TV_HOST=… HOMIE_TV_KEY=… HOMIE_TV_SHOT_DIR=/tmp/shots go test -tags integration -count=1 -v -run
LiveScreenshot ./provider/lgwebos` (see [docs/TESTING.md](../TESTING.md)), or the tool itself through Homie.

## Sources

- openlgtv webOS hacking notes (Informatic): https://gist.github.com/Informatic/1983f2e501444cf1cbd182e50820d6c1
  (`ssap://tv/executeOneShot` returns an `imageUri` HTTP link; luna service name; methods and formats)
- LG webOS cheatsheet (AkdM): https://gist.github.com/AkdM/c1571b2b0577f1bdb16011eb9b905803 (default 960x540, `width` and
  `height`, the SSAP alias)
- webOSBrew commands cheatsheet: https://www.webosbrew.org/pages/commands-cheatsheet (methods, formats, service rename)
- webosbrew/dev-manager-desktop #419: https://github.com/webosbrew/dev-manager-desktop/issues/419 (`CAPTURE_ERROR_03`,
  explicit size on webOS 4.10, `capturedWidth: 0`)
- kiwaili/home-assistant-lg-tv: https://github.com/kiwaili/home-assistant-lg-tv (`capture.py`, `tv.py`: payload, method
  order, black-frame detection, `401` on webOS 6+, HTTP 3000 / HTTPS 3001 download URLs)
- nicohabets/glowcast #2: https://github.com/nicohabets/glowcast/issues/2 (G3: 960x540 JPEG of about 80 KB, 3.4 captures
  per second, self-signed certificate, reuses HA's pairing without a prompt, live TV and HDMI console confirmed)
- Bake-Ware/rook #373: https://github.com/Bake-Ware/rook/pull/373 (payload, `https://TV:3001/resources/…/capture.jpg`,
  fetch only from the TV's host, redirects off)
- kaaburgh/clean-webos-tv #2: https://github.com/kaaburgh/clean-webos-tv/pull/2 (webOS 25: HTTPS `imageUri`, certificate
  failure, redirects off, host check)
- ishiishikou/lg-webos-tv: https://github.com/ishiishikou/lg-webos-tv (about 2.5 fps JPEG 960x540; live DTV and recording
  playback captured; `capture.client` group is private)
- Glasshouse TV research: https://rorygallagher2024.github.io/glasshouse/development/TV-RESEARCH/ (webOS 9.2.2 `DISPLAY`
  capture and HDMI)
- Seagey/couch-tv #61: https://github.com/Seagey/couch-tv/issues/61 (screenshots survive on webOS 26)
- aiowebostv manifest (the permission list homie-tv sends): https://github.com/home-assistant-libs/aiowebostv
- Elgato on HDCP and the PS5: https://help.elgato.com/hc/en-us/articles/360040482032

All of these are community notes: LG has no public documentation of the capture call or of the permission it needs.
