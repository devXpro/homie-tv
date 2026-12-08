<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/banner-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/banner-light.svg">
    <img alt="homie-tv — your LG TV, by voice. A Homie plugin." src="docs/assets/banner-dark.svg" width="100%">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/devXpro/homie-tv/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/devXpro/homie-tv/actions/workflows/ci.yml/badge.svg"></a>
  <a href="https://github.com/devXpro/homie-tv/releases"><img alt="Release" src="https://img.shields.io/github/v/release/devXpro/homie-tv?include_prereleases&sort=semver"></a>
  <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/github/license/devXpro/homie-tv"></a>
</p>

The TV plugin for [Homie](https://github.com/devXpro/homie). Say *"turn on the TV"*, *"volume twenty"* or
*"switch to HDMI 2"* to ChatGPT or Claude, and your LG TV does it. The hub starts homie-tv and speaks MCP to it over stdio; homie-tv
talks to the TV on your home network — no LG account, no cloud.

## Supported TVs

| Family | How | Status |
|---|---|---|
| **LG webOS** | the local "second screen" API (SSAP) on `ws://<tv>:3000`, Wake-on-LAN for power on | ✅ tested: an **LG webOS 3.x TV** (2017), webOS 3.9.3, over Wi-Fi |
| LG webOS on newer firmware (roughly 2020+) | needs `wss://<tv>:3001` | ⏳ not yet |

Other webOS models of the same generation are likely to work; please report yours.

## Set up the TV

Once, on the TV (webOS 3.x menu names; newer firmware moves them a little):

1. **LG Connect Apps** — Settings → Network → *LG Connect Apps* → **On**.
2. **Mobile TV On** — Settings → General → *Mobile TV On* → *Turn on via Wi-Fi* → **On**. This is what lets the TV be
   turned on.
3. **Quick Start+** — Settings → General → *Quick Start+* → **On**. Faster and more reliable wake-ups.
4. **A fixed IP** — a DHCP reservation for the TV in your router.

Why each one matters, the limits, and what to do when a TV does not wake: [docs/families/lg-webos.md](docs/families/lg-webos.md).

## Install

In the Homie admin (`https://<your host>/`):

1. **Devices → Add devices** → the TV module under *Recommended* → **Install**.
2. Switch the TV on. Open **TVs** → **Find TVs**.
3. **Add a TV** with its IP address and a name people will say: *Living room TV*.
4. Tap the TV → **Pair a TV**, and press **OK** on the remote within two minutes. No remote at hand: **Pair a TV with
   a code**: the TV shows a code, and the same window asks for it.
5. **What it does → Turn TV on → Try without an assistant.**

Then start a new chat in ChatGPT or Claude so the assistant sees the new tools
([how](https://github.com/devXpro/homie/blob/main/docs/USING.md#when-tools-change)).

A local build instead of a release:

```sh
homed plugin add --id tv -- /path/to/homie-tv serve
```

## Tools

The assistant tools are what ChatGPT and Claude can call. The admin tools appear only in the admin and the `homed` CLI. Every
tool has an English title and description for the model, and Russian texts for the admin.

| Tool | Title (EN) | Название (RU) | Audience | What it does |
|---|---|---|---|---|
| `tv_list` | List TVs | Телевизоры | assistant · inventory | the TVs with their state: `on`, `off` or `offline` |
| `tv_power_on` | Turn TV on | Включить телевизор | assistant | Wake-on-LAN, then waits up to 40 s until the TV answers |
| `tv_power_off` | Turn TV off | Выключить телевизор | assistant | standby |
| `tv_set_volume` | Set TV volume | Громкость | assistant | `percent` 0–100, the TV's own speakers |
| `tv_set_input` | Switch TV input | Источник | assistant | `input`: `tv` (live TV) or `hdmi1`…`hdmi4` |
| `tv_screenshot` | Take a TV screenshot | Скриншот телевизора | assistant | a JPEG or PNG of what the TV shows now, as an MCP image plus one sentence; may come out black for copy-protected (HDCP) content, and says so. Read-only. [Details](docs/families/lg-webos.md#screenshots) |
| `tv_discover` | Find TVs | Найти телевизоры | admin | SSDP search of the LAN, up to 10 s, with progress |
| `tv_add` | Add a TV | Добавить телевизор | admin | adds the TV at `host`; reads its model, and its MAC address when the ARP table has it |
| `tv_pair` | Pair a TV | Подключить кнопкой OK | admin | the TV shows a prompt; press OK on the remote (progress: «Нажмите OK на пульте телевизора»); then the TV's own MAC address is saved |
| `tv_pair_code` | Pair a TV with a code | Подключить по коду | admin | no remote needed: the TV shows a code on its screen and the admin asks for it in the same window (a code is valid for 2 minutes; a wrong one is asked for again); then the TV's own MAC address is saved. Needs Homie 0.3 or later, and the admin: the CLI cannot answer its question |
| `tv_remove` | Remove a TV | Удалить телевизор | admin | forgets the TV and its pairing |
| `tv_rename` | Rename a TV | Переименовать телевизор | admin | a new display name; the id stays |

The assistant tools take an optional `tv` (id or name). With one TV it can be left out, so *"turn on the TV"* just
works; with several, a wrong or missing name returns the list of TVs to choose from.

`tv_screenshot` is how an assistant *sees* a TV, for example a console on an HDMI input. The TV decides what it hands over:
copy-protected pictures (HDCP: some consoles, streaming apps, players) may be black or refused, and the tool says so.
Newer LG firmware may refuse the call for outside apps. Re-pairing is the only thing the plugin can try for a missing
permission. What is known and what still needs a live check: [docs/progress/SCREENSHOT.md](docs/progress/SCREENSHOT.md).

Results are one short sentence (*"Living room TV is on."*). Failures say what to do: *"Living room TV did not wake up. Check that Mobile TV On → Turn on via Wi-Fi is enabled in
the TV settings, or turn it on with the remote."*

## Commands

```sh
homie-tv serve      # MCP over stdio: what the hub runs (also the default)
homie-tv discover   # print the LG webOS TVs on this network (read-only)
homie-tv version
```

## Data and security

The TVs live in `tvs.json` (mode 0600) in `HOMIE_DATA_DIR`, which the hub sets (outside the hub: `./data`). It holds
each TV's pairing key, so treat it as a secret. webOS 3.x serves SSAP over plain `ws://`, so the key crosses your LAN
unencrypted: keep the TV on a network only trusted devices join. Details:
[docs/families/lg-webos.md](docs/families/lg-webos.md#security).

## Development

```sh
make build       # bin/homie-tv
make test        # go test -race ./...
make lint        # golangci-lint v2, see .golangci.yml
make test-live   # read-only checks against the real LAN: SSDP search and webOS hello
```

`pluginkit` comes from the tagged Homie release in `go.mod` (`github.com/devXpro/homie v0.2.0`). Test suites:
[docs/TESTING.md](docs/TESTING.md). How plugins work, and how to write one:
[Homie: Writing a plugin](https://github.com/devXpro/homie/blob/main/docs/PLUGINS.md).

## License

[MIT](LICENSE)
