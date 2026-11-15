# LG webOS TVs

gpt-tv controls LG webOS TVs through their local "second screen" API (SSAP): a WebSocket on port 3000 that LG's own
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
2. `tv_add(host)` reads the name and model from the TV's UPnP description and the MAC address from the ARP table.
3. `tv_pair(tv)` — the TV shows a prompt; press **OK** on the remote within 2 minutes. The TV issues a client key; the
   plugin keeps it in `tvs.json`.

The pairing prompt lists the permissions of the "LG Remote App" manifest (copied from home-assistant-libs/aiowebostv),
because that signed manifest is the one older firmware accepts.

## How the commands map

| Tool | SSAP request |
|---|---|
| `tv_power_on` | no SSAP: a Wake-on-LAN magic packet to `255.255.255.255:9`, repeated every 2 s until `hello` answers (40 s) |
| `tv_power_off` | `ssap://system/turnOff` |
| `tv_set_volume` | `ssap://audio/setVolume` `{"volume": n}` (webOS already uses 0-100) |
| `tv_set_input` hdmiN | `ssap://tv/switchInput` `{"inputId": "HDMI_N"}` |
| `tv_set_input` tv | `ssap://system.launcher/launch` `{"id": "com.webos.app.livetv"}` (webOS has no "TV" input) |
| `tv_list` state | `hello` with a 1.5 s timeout: answers → `on`; no answer but the TV answers ARP → `off`; else `offline` |

Every command opens its own connection, registers with the stored key and sends one request. A key the TV has
forgotten makes it show the pairing prompt; the plugin then closes the connection and reports "not paired".

## Limits

- **ws:3000 only.** Newer firmware (roughly webOS 5+ / 2020+) closes plain `ws://:3000` and wants `wss://:3001` with
  the TV's self-signed certificate, and some reject the old signed manifest. Neither is handled yet.
- **Wake over Wi-Fi is flaky** on some models: the Wi-Fi chip may sleep in deep standby. Quick Start+ helps; a wired
  connection helps more. A TV in deep standby may not even answer ARP, and then `tv_list` shows it as `offline`
  rather than `off`, even though `tv_power_on` may still wake it.
- The volume applies to the TV's own speakers; with sound going to a soundbar or receiver it may do nothing.
- The plugin finds TVs by IPv4 address only.

## Tested

LG 49UJ634V-ZD (2017), webOS 3.9.3, over Wi-Fi: SSAP on `ws://:3000`, pairing types PIN, PROMPT and COMBINED.
