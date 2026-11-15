# Testing

## Unit tests and lint

```sh
make test   # go test -race ./...
make lint   # golangci-lint run ./...  (golangci-lint v2.12.2 built with go1.26)
```

`go.mod` replaces `github.com/devXpro/gpt-home` with `../gpt-home`, so a gpt-home checkout must sit next to this repo.

What the suites cover (no network beyond loopback, no TV):

- `tv` — input parsing (`tv`, `hdmi1`..`hdmi4` and spoken variants).
- `internal/wol` — the magic packet and sending it to a local UDP listener.
- `provider/lgwebos` — against a fake SSAP WebSocket server: register with a known key, a stale key → `ErrNotPaired`,
  pairing PROMPT → `registered`, a declined prompt, a request error, the URI and payload of every command, `hello`
  without an id, an unreachable TV, `PowerOn` sending Wake-on-LAN to a local UDP listener until the fake wakes, and
  the wake timeout.
- `internal/store` — `tvs.json`: add, get, update, remove, mode 0600 in a 0700 dir, the exact file format, a corrupt
  file, concurrent writers.
- `internal/discovery` — against a fake SSDP responder and a fake UPnP description server on loopback: the webOS
  search, the `ssdp:all` fallback filtered by SERVER, a LOCATION on a foreign host ignored, unicast probe, deadline
  handling; parsers for `arp -n` (macOS) and `/proc/net/arp` (Linux).
- `internal/tools` — an in-memory MCP client: the 5 assistant and 5 admin tools with their `_meta` (audience,
  inventory role, timeouts) and annotations, every tool with fake TVs, picking a TV by id or name, error hints, and that
  no result ever carries the pairing key.
- `cmd/gpt-tv` — builds the binary and talks MCP to `gpt-tv serve` over stdio, as the hub does.

## Live tests (LAN, read-only)

```sh
make test-live   # go test -tags integration -count=1 -v -run Live ./...
```

They only search (SSDP), read the UPnP description and the ARP table, and say `hello` on port 3000: no pairing, no
commands. A TV that is switched off is skipped, not failed. `GPT_TV_HOST` picks the TV for the hello test (default
`192.168.68.66`). On macOS the terminal or app running them needs Local Network permission.

By hand:

```sh
make build && bin/gpt-tv discover
```
