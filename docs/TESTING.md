# Testing

## Unit tests and lint

```sh
make test   # go test -race ./...
make lint   # golangci-lint run ./...  (golangci-lint v2.12.2 built with go1.26)
```

What the suites cover (no network beyond loopback, no TV):

- `tv` — input parsing (`tv`, `hdmi1`..`hdmi4` and spoken variants).
- `internal/wol` — the magic packet, sending it to local UDP listeners (one bad address does not stop the others), and
  the directed broadcast of the TV's subnet picked from made-up interface lists (the TV's subnet, a full-tunnel VPN, a
  routed subnet, a /31, loopback).
- `provider/lgwebos` — against a fake SSAP WebSocket server: register with a known key, a stale key → `ErrNotPaired`,
  pairing PROMPT → `registered`, a declined prompt, pairing with a code (PIN: the code shown, `setPin`, `registered`
  before or after its reply, a wrong code and then the right one, a wrong code that ends the pairing, a TV that shows
  its OK prompt instead, a known key, `Close` and the session timeout), `MAC` from `getinfo` and `getStatus` (the
  interface with the TV's address, the only connected one, the only address, a zero address, two addresses and no
  status → both, none, not paired), `PowerOn` waking a TV on the second of two addresses, a request error, the URI
  and payload of every command, `hello`
  without an id, an unreachable TV, a handshake redirect that is never followed (the other server gets no request),
  `IsOn` (power states `Active`/`Screen Off` → on, `Active Standby`/`Suspend` → off, `hello` decides without a key,
  with a stale key or when `getPowerState` fails, and it hangs up at once on a pairing prompt), `PowerOn` sending
  Wake-on-LAN to a local UDP listener until the fake wakes, the wake targets worked out from the TV's host, and the
  wake timeout.
- `internal/shot` — the picture handed to the assistant: a small JPEG and PNG pass through untouched, a big PNG and a
  wide JPEG are shrunk and encoded as a JPEG within 300 KB, a black frame (all black, near black, black middle with a
  bright edge) against a grey picture and a scene, and garbage, a GIF and a cut-off PNG refused.
- `provider/lgwebos` screenshots — against the fake SSAP server with a fake picture server: the capture request
  (path, method, format, size) and the picture fetched from the TV's address although the `imageUri` names another
  host, a black `DISPLAY` capture that makes it try the next methods, all methods black (the first picture returned
  as black), `401` → not permitted, `404` → unsupported, a refusal on every method, a size the firmware rejects asked
  again without one, a big PNG shrunk, a page that is not a picture, a picture over 10 MB, a redirect from the picture
  server never followed, a self-signed HTTPS picture server, a picture server that hangs, no key, a stale key, a
  sleeping TV.
- `internal/store` — `tvs.json`: add, get, update, remove, mode 0600 in a 0700 dir, the exact file format, a corrupt
  file, concurrent writers.
- `internal/discovery` — against a fake SSDP responder and a fake UPnP description server on loopback: the webOS
  search, the `ssdp:all` fallback filtered by SERVER, a LOCATION on a foreign host ignored, a description redirect that
  is never followed, unicast probe, deadline handling, filling in the TVs found concurrently within a deadline (with
  lookups that hang), the multicast interface picked from made-up interface lists (default route, VPN tunnel, the
  TV's subnet, no default route); the ARP entry found in made-up routing-table messages (macOS: an incomplete entry
  before the complete one, another host, a zero address), a read of the real table, MAC normalization and the
  `/proc/net/arp` parser (Linux).
- `internal/tools` — an in-memory MCP client: the 5 assistant and 6 admin tools with their `_meta` (audience,
  inventory role, timeouts) and annotations, every tool with fake TVs, picking a TV by id or name, error hints, the
  `tv_list` states (on, standby, ARP only, offline), that every successful result repeats its text as the structured
  `message`, and that no result ever carries the pairing key; `tv_add` without a MAC address; the TV's own MAC address
  saved after pairing (the one from `tv_add` kept when the TV does not say, and picking one of the two addresses the
  TV gives, else both kept); pairing with a code in one call, the client answering the tool's questions as the hub
  does: the question with its form and Russian texts, a wrong code asked for again and then the right one (spaces
  dropped) on the same TV session, the question closed, a pairing the TV ends, no code shown (nothing asked), a TV
  that still knows the key, and a code that comes after the pairing expired; `tv_screenshot`: the image and the
  sentence (once, with the same message in the structured content), a black result that is still returned and says
  why, every error with what to do (not paired, off, no permission → re-pair, no call, refused), picking the TV.
- `cmd/homie-tv` — builds the binary and talks MCP to `homie-tv serve` over stdio, as the hub does.

## Live tests (LAN, read-only)

```sh
make test-live   # go test -tags integration -count=1 -v -run Live ./...
```

They only search (SSDP), read the UPnP description and the ARP table, and say `hello` on port 3000: no pairing, no
commands. A TV that is switched off is skipped, not failed. `HOMIE_TV_HOST` is the address of the TV for the hello test (required; without it the test is skipped,
for example `192.0.2.20`). On macOS the terminal or app running them needs Local Network permission.

A screenshot test needs a paired TV, so it needs the client key too and is skipped without it:

```sh
HOMIE_TV_HOST=192.0.2.20 HOMIE_TV_KEY=<the "key" of the TV in tvs.json> HOMIE_TV_SHOT_DIR=/tmp/shots \
  go test -tags integration -count=1 -v -run LiveScreenshot ./provider/lgwebos
```

It takes one screenshot and logs the size, the method and whether it is black; with `HOMIE_TV_SHOT_DIR` the picture is
kept there. Run it with a PlayStation on the HDMI input, on the home screen and in an app, to see what the TV hands
over. The key never goes to the log.

By hand:

```sh
make build && bin/homie-tv discover
```
