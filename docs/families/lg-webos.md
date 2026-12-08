# LG webOS TVs

homie-tv controls LG webOS TVs through their local "second screen" API (SSAP): a WebSocket on port 3000 that LG's own
phone app uses. Nothing goes through LG's cloud.

## TV setup

Do this once on the TV (menu names from webOS 3.x; newer firmware moves them a little):

1. **LG Connect Apps** — Settings → Network → *LG Connect Apps* → On. Without it port 3000 is closed.
2. **Mobile TV On** — Settings → General → *Mobile TV On* → *Turn on via Wi-Fi* (or *via Network*) → On. This lets
   Wake-on-LAN turn the TV on. Without it `tv_power_on` cannot work; everything else still does.
3. **Quick Start+** — Settings → General → *Quick Start+* → On. The TV wakes faster and keeps its network up in
   standby. It uses a little more power in standby.
4. **DHCP reservation** — give the TV a fixed address in the router (on a TP-Link Deco: *Advanced → Address
   Reservation*). The plugin stores the IP address; if it changes, remove and add the TV again.

## Adding a TV

With the TV switched on:

1. `tv_discover` lists the TVs that answer the SSDP search (`urn:lge-com:service:webos-second-screen:1`, or any device
   whose SERVER header names webOS).
2. `tv_add(host)` reads the name and model from the TV's UPnP description and the MAC address from the ARP table. The
   plugin reads the kernel's table itself (on macOS a routing-table dump, as `arp` does) instead of running `arp`: an
   `arp` the plugin started was seen to get no entries at all from macOS's local network privacy. Under `homed` on
   macOS even the plugin's own read can come back empty. A TV whose address is not in the table is added all the
   same; it says its MAC address when it pairs.
3. Pair it, one of two ways. The TV issues a client key; the plugin keeps it in `tvs.json`.
   - `tv_pair(tv)` — the TV shows a prompt; press **OK** on the remote within 2 minutes.
   - Without a remote: `tv_pair_code(tv)` registers with pairing type `PIN`, so the TV shows a code on its screen,
     and asks the person for it in the same call (a question: the Homie admin shows it in the tool's window and runs
     the tool again with the answer). The plugin sends the code (`ssap://pairing/setPin`) on the registration's
     connection, which it keeps open for 2 minutes between the two rounds. A code the TV turns down is asked for
     again; when the TV ends the pairing, or the person closes the question, pairing starts over with a new code.
4. Once paired, the plugin asks the TV for its MAC address (`ssap://com.webos.service.connectionmanager/getinfo`,
   with `getStatus` to tell the wired interface from Wi-Fi) and keeps it for Wake-on-LAN, in place of the one from
   the ARP table. webOS 3.5 lists both addresses but has no `getStatus` over SSAP (404): then the address from the
   ARP table picks the interface, and without it the plugin keeps both and `tv_power_on` wakes both; the interface
   not in use ignores its packet.

The pairing prompt lists the permissions of the "LG Remote App" manifest (copied from home-assistant-libs/aiowebostv),
because that signed manifest is the one older firmware accepts.

`tv_discover` takes up to 10 s: one or two 3 s search rounds, then the name, model and MAC of all the TVs found at
once, for at most 4 s; a TV whose description or ARP entry is late comes back without those fields. A multicast search
has no route to follow, so the plugin picks the interface: `tv_add` searches on the interface whose subnet holds the
TV's address; `tv_discover` uses the default-route interface, unless that is a VPN tunnel (a point-to-point link such
as `utun` on macOS), and then the first interface with a private (RFC 1918) address.

## How the commands map

| Tool | SSAP request |
|---|---|
| `tv_power_on` | no SSAP: Wake-on-LAN magic packets to `255.255.255.255:9` and to the directed broadcast of the TV's subnet (e.g. `192.0.2.255:9` on a /24), repeated every 2 s until `hello` answers (40 s) |
| `tv_power_off` | `ssap://system/turnOff` |
| `tv_set_volume` | `ssap://audio/setVolume` `{"volume": n}` (webOS already uses 0-100) |
| `tv_set_input` hdmiN | `ssap://tv/switchInput` `{"inputId": "HDMI_N"}` |
| `tv_set_input` tv | `ssap://system.launcher/launch` `{"id": "com.webos.app.livetv"}` (webOS has no "TV" input) |
| `tv_screenshot` | `ssap://tv/executeOneShot` `{"path": "/tmp/homie-tv-screenshot.jpg", "method": "DISPLAY", "format": "JPG", "width": 960, "height": 540}`, then an HTTP GET of the `imageUri` it returns; see [Screenshots](#screenshots) |
| `tv_list` state | within 3 s: `hello`, then for a paired TV `register` and `ssap://com.webos.service.tvpower/power/getPowerState`; state `Active` or `Screen Off` → `on`, any other (`Active Standby`, `Suspend`, ...) → `off`; no `hello` answer but the TV answers ARP → `off`; else `offline` |

**Power state.** In "Active Standby" a TV answers `hello` with its screen and sound off, so `hello` alone would call it
`on`; the power state tells. Only a paired TV can be asked. Without a key, with a key the TV forgot, or on firmware
without the power service (an error reply or `returnValue: false`), an answer to `hello` still means `on`.

**Wake-on-LAN.** The limited broadcast leaves through one interface only, the default route's; behind a full-tunnel
VPN that is the tunnel, and the packet never reaches the TV. The directed broadcast follows the route to the TV's
subnet: the network of the local interface that holds the TV's address. For a TV on another subnet it is the TV's
address under the mask of the interface that routes to it, which only helps if the router forwards directed
broadcasts.

## Screenshots

`tv_screenshot` asks the TV for a picture of its screen and hands it to the assistant as an MCP image (JPEG or PNG) with
one sentence. It is read-only: the TV writes a temporary file (`/tmp/homie-tv-screenshot.jpg`) and serves it.
It exists to see what a TV shows, most of all a console on an HDMI input.

**How it works.** The call `ssap://tv/executeOneShot` is undocumented by LG but used by open-source clients. The plugin
sends it on a registered connection, as every other command. The TV replies with an `imageUri`, an address of the
TV's own HTTP server (`http://` on port 3000 on older firmware, `https://` on 3001 with a self-signed certificate on
newer). The plugin downloads the picture from the TV's address, whatever host the `imageUri` names (a TV often
advertises `localhost` or its own name), with a short timeout, no redirects, no proxy and at most 10 MB. If the port
does not answer, it tries the same path on the other of 3000/3001. The certificate of the HTTPS fetch is not verified
(the TV has no other kind), which is why the request goes to the TV's address only.

**What it asks for.** `DISPLAY` first: the whole screen as the TV composes it (the video plane, apps and menus), at
960×540, the size the TV uses by default. webOS 4 turns a capture without a size down (`CAPTURE_ERROR_03`); a firmware that
turns the size down is asked again without one. If the picture is flat black in the middle, the other methods follow:
`SCREEN_WITH_SOURCE_VIDEO`, `VIDEO`, `SOURCE`; the first picture with something in it wins. When every method is
black the first (`DISPLAY`) picture is returned with the words *black* and the methods tried, so the assistant, and
the person, can see what the TV gave.

**What the assistant gets.** A JPEG as the TV sent it, or a PNG (a small one unchanged); a picture over 300 KB or wider
than 1280 pixels is shrunk by a whole factor and encoded again as a JPEG that fits in 300 KB. The structured result
carries `width`, `height`, `bytes`, `mime`, `method`, `tried` and `black`.

**Failures, in the words the tool uses:**

| The TV says | The tool |
|---|---|
| nothing (off, not on the network) | the TV is off or not on the network: turn it on first |
| `401 insufficient permissions` | this pairing does not allow screenshots: re-pair (remove the TV, add it again, pair it, so the TV issues a new key); newer firmware (webOS 6 and later) may block the call for outside apps altogether |
| `404` / no such service | the firmware has no screenshot call |
| `returnValue: false` or an error for every method | the TV refused: the picture of some sources is withheld; try another input or app |
| a flat black picture in every method | the picture comes back, marked black: nothing is shown (no signal, the source asleep) or the content is copy-protected |

**Permissions.** No source names the permission `executeOneShot` needs. The manifest the plugin registers with
(aiowebostv's) already lists `CONTROL_TV_SCREEN` and `CONTROL_DISPLAY`, and the tools that used the same manifest
(Home Assistant's own pairing, reused) took screenshots without a new prompt, so the manifest is unchanged. Re-pairing
issues a key under the same manifest: it only helps when the TV granted this client less the first time. A pairing the
TV still knows is confirmed without a new prompt, so a real re-pair means `tv_remove`, `tv_add` and a pairing again.

**Protected content.** Whether a console on HDMI shows up depends on the TV: HDCP-protected pictures may be blacked out
by the capture, and webOS 9.2.2 was seen to leave an HDMI *app's* picture out of a `DISPLAY` capture. The Home Assistant
integration that does the same treats a flat black result in every method as "the TV withheld the video plane"
(protected content). Nothing here circumvents that; the point of the tool is to find out what the TV hands over. Sources and what has not been checked on a real TV:
[docs/progress/SCREENSHOT.md](../progress/SCREENSHOT.md).

## A forgotten key

Every command opens its own connection, registers with the stored key and sends one request; the `tv_list` power
check registers too. If the TV has forgotten the key (after a factory reset, for example), **every** command makes it
show the pairing prompt. The plugin does not wait for an answer: it hangs up at once, the command reports "not
paired", and `tv_list` falls back to `hello`. So a forgotten key can also bring up the prompt when someone only reads
the TV list.

To fix it, turn the TV on and pair it again (`tv_pair` and **OK** on the remote, or `tv_pair_code` and the code on
the screen); the new key replaces the old one. If pairing keeps failing, or the TV has a new address, remove it
with `tv_remove` and set it up again with `tv_add` and a pairing.

## Security

- **The client key travels in clear.** webOS 3.x serves SSAP as plain `ws://` on port 3000; `wss://` on port 3001
  uses a self-signed certificate and is not used yet. Every connection sends the key in its `register` message, so
  anyone who can sniff the LAN (Wi-Fi traffic, a mirrored switch port) can capture the key and control the TV with it.
  Keep the TV on a network that only trusted devices join.
- **No redirects.** The SSAP handshake and the fetch of the UPnP description follow no HTTP redirect, so neither the
  key nor the description request goes to any host but the TV's address.

## Limits

- **ws:3000 only.** Newer firmware (roughly webOS 5+ / 2020+) closes plain `ws://:3000` and wants `wss://:3001` with
  the TV's self-signed certificate, and some reject the old signed manifest. Neither is handled yet.
- **Wake over Wi-Fi is flaky** on some models: the Wi-Fi chip may sleep in deep standby. Quick Start+ helps; a wired
  connection helps more. A TV in deep standby may not even answer ARP, and then `tv_list` shows it as `offline`
  rather than `off`, even though `tv_power_on` may still wake it.
- **Screenshots are best effort.** The call is undocumented and differs between firmwares (size required or not, HTTP or
  HTTPS picture, black for protected content, `401` on some newer TVs), and has not been tried on a real TV yet; see [docs/progress/SCREENSHOT.md](../progress/SCREENSHOT.md).
- The volume applies to the TV's own speakers; with sound going to a soundbar or receiver it may do nothing.
- The plugin finds TVs by IPv4 address only.

## Tested

An LG webOS 3.x TV (2017), webOS 3.9.3, over Wi-Fi: SSAP on `ws://:3000`, pairing types PIN, PROMPT and COMBINED.
