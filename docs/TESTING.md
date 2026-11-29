# Testing

## Unit tests and lint

```sh
make test   # go test -race ./...
make lint   # golangci-lint run ./...  (golangci-lint v2.12.2 built with go1.26)
```

`go.mod` replaces `github.com/devXpro/homie` with `../homie`, so a homie checkout must sit next to this repo.

What the suites cover (no network beyond loopback, no TV):

- `tv` — input parsing (`tv`, `hdmi1`..`hdmi4` and spoken variants).
- `internal/wol` — the magic packet, sending it to local UDP listeners (one bad address does not stop the others), and
  the directed broadcast of the TV's subnet picked from made-up interface lists (the TV's subnet, a full-tunnel VPN, a
  routed subnet, a /31, loopback).
- `provider/lgwebos` — against a fake SSAP WebSocket server: register with a known key, a stale key → `ErrNotPaired`,
  pairing PROMPT → `registered`, a declined prompt, a request error, the URI and payload of every command, `hello`
  without an id, an unreachable TV, a handshake redirect that is never followed (the other server gets no request),
  `IsOn` (power states `Active`/`Screen Off` → on, `Active Standby`/`Suspend` → off, `hello` decides without a key,
  with a stale key or when `getPowerState` fails, and it hangs up at once on a pairing prompt), `PowerOn` sending
  Wake-on-LAN to a local UDP listener until the fake wakes, the wake targets worked out from the TV's host, and the
  wake timeout.
- `internal/store` — `tvs.json`: add, get, update, remove, mode 0600 in a 0700 dir, the exact file format, a corrupt
  file, concurrent writers.
- `internal/discovery` — against a fake SSDP responder and a fake UPnP description server on loopback: the webOS
  search, the `ssdp:all` fallback filtered by SERVER, a LOCATION on a foreign host ignored, a description redirect that
  is never followed, unicast probe, deadline handling, filling in the TVs found concurrently within a deadline (with
  lookups that hang), the multicast interface picked from made-up interface lists (default route, VPN tunnel, the
  TV's subnet, no default route); parsers for `arp -n` (macOS) and `/proc/net/arp` (Linux).
- `internal/tools` — an in-memory MCP client: the 5 assistant and 5 admin tools with their `_meta` (audience,
  inventory role, timeouts) and annotations, every tool with fake TVs, picking a TV by id or name, error hints, the
  `tv_list` states (on, standby, ARP only, offline), that every successful result repeats its text as the structured
  `message`, and that no result ever carries the pairing key.
- `cmd/homie-tv` — builds the binary and talks MCP to `homie-tv serve` over stdio, as the hub does.

## Live tests (LAN, read-only)

```sh
make test-live   # go test -tags integration -count=1 -v -run Live ./...
```

They only search (SSDP), read the UPnP description and the ARP table, and say `hello` on port 3000: no pairing, no
commands. A TV that is switched off is skipped, not failed. `HOMIE_TV_HOST` is the address of the TV for the hello test (required; without it the test is skipped,
for example `192.0.2.20`). On macOS the terminal or app running them needs Local Network permission.

By hand:

```sh
make build && bin/homie-tv discover
```
