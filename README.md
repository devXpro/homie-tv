# gpt-tv

The TV plugin for [GPT-Home](https://github.com/devXpro/gpt-home): it lets ChatGPT turn your TV on and off, set the
volume and switch inputs. The hub starts it and speaks MCP to it over stdio; the plugin talks to the TV on the LAN.

Supported TVs: **LG webOS** over the local SSAP API (`ws://<tv>:3000`). Setup and limits:
[docs/families/lg-webos.md](docs/families/lg-webos.md).

## Tools

| Tool | Who sees it | What it does |
|---|---|---|
| `tv_list` | assistant | TVs with their power state (`on`, `off`, `offline`); the hub's device list |
| `tv_power_on` | assistant | Wake-on-LAN, then waits up to 40 s for the TV |
| `tv_power_off` | assistant | standby |
| `tv_set_volume` | assistant | `percent` 0..100 |
| `tv_set_input` | assistant | `input`: `tv` (live TV) or `hdmi1`..`hdmi4` |
| `tv_discover` | admin | SSDP search of the LAN |
| `tv_add` | admin | adds the TV at `host`; reads its model and MAC |
| `tv_pair` | admin | the TV shows a prompt; press OK on the remote |
| `tv_remove` | admin | forgets a TV and its pairing |
| `tv_rename` | admin | new display name |

The assistant tools take an optional `tv` (id or name); it can be left out when only one TV is set up.

## Commands

```sh
gpt-tv serve      # MCP over stdio; what the hub runs (also the default)
gpt-tv discover   # print the LG webOS TVs on this network (read-only)
gpt-tv version
```

## Data

The TVs live in `tvs.json` (mode 0600) in `GPT_HOME_DATA_DIR`, which the hub sets; outside the hub it is `./data`.
The file holds each TV's pairing key, so treat it as a secret.

## Development

```sh
make build   # bin/gpt-tv
make test    # go test -race ./...
make lint    # golangci-lint v2, see .golangci.yml
```

`go.mod` has `replace github.com/devXpro/gpt-home => ../gpt-home` so that `pluginkit` comes from a sibling checkout of
gpt-home. This is for development only and goes away once gpt-home publishes a tagged `pluginkit`. More in
[docs/TESTING.md](docs/TESTING.md).

## License

MIT
