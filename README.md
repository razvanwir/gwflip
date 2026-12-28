# gwflip

Watches the default gateway and logs every change with a timestamp.
Written in Go, standard library only, no dependencies.

Built for the classic support question: "the internet keeps dropping" —
is the default route actually flipping between, say, Ethernet and Wi-Fi,
or between two routers? Leave gwflip running, then read the log.

## Install

```bash
go install github.com/razvanwir/gwflip@latest
```

Or build from source:

```bash
git clone https://github.com/razvanwir/gwflip
cd gwflip
go build -o gwflip .
```

On Windows: `go build -o gwflip.exe .`

## Usage

```bash
# Current default gateway and interface, then exit
gwflip
gwflip once --format json

# Watch: poll every 5s, log initial route + every change
gwflip watch --interval 5s

# Watch for 10 minutes, append JSONL events to a log file
gwflip watch --interval 5s --duration 10m --format jsonl --log gwflip.jsonl

# Alert when the gateway flips 3 times inside 5 minutes (the defaults)
gwflip watch --flip-count 3 --flip-window 5m --log gwflip.jsonl --format jsonl

# Summarise a log afterwards
gwflip report --log gwflip.jsonl
gwflip --report gwflip.jsonl

# Same summary as one structured JSON object, for scripts and tickets
gwflip report --log gwflip.jsonl --format json
gwflip report --log gwflip.jsonl --json

# Or one key=value summary line
gwflip report --log gwflip.jsonl --quiet
# events=5 changes=3 alerts=1 errors=0 skipped=0 last_gateway=198.51.100.1 interface=wlan0
```

Example `once` output:

```
gateway=192.0.2.1 interface=eth0 metric=100
```

Example watch output (text format):

```
2026-12-22T12:00:00Z initial gateway=192.0.2.1 interface=eth0 metric=100
2026-12-22T12:04:31Z change gateway=198.51.100.1 interface=wlan0 previous_gateway=192.0.2.1 previous_interface=eth0 metric=600
2026-12-22T12:05:02Z change gateway=192.0.2.1 interface=eth0 previous_gateway=198.51.100.1 previous_interface=wlan0 metric=100
2026-12-22T12:05:40Z change gateway=198.51.100.1 interface=wlan0 previous_gateway=192.0.2.1 previous_interface=eth0 metric=600
2026-12-22T12:05:40Z alert gateway=198.51.100.1 interface=wlan0 changes_in_window=3 window=5m0s message="gateway flipped 3 times in 5m0s"
```

The same events with `--format jsonl` (one JSON object per line, ready
to attach to a ticket or feed to a script):

```json
{"timestamp":"2026-12-22T12:00:00Z","type":"initial","gateway":"192.0.2.1","interface":"eth0","metric":100}
{"timestamp":"2026-12-22T12:04:31Z","type":"change","gateway":"198.51.100.1","interface":"wlan0","previous_gateway":"192.0.2.1","previous_interface":"eth0","metric":600}
```

Example report:

```
events: 5 (changes: 3, alerts: 1, errors: 0)
period: 2026-12-22T12:00:00Z -> 2026-12-22T12:05:40Z (5m40s)
last gateway: 198.51.100.1 via wlan0
gateways seen:
  192.0.2.1  periods=2  active=5m9s
  198.51.100.1  periods=2  active=31s
```

The same report with `--format json` (or `--json`), for attaching to a
ticket or feeding to a script. Durations are whole seconds; the final,
still-open period contributes no `active_seconds`, since the log does not
say when it ended. An empty log still yields a valid summary with zero
counts and `"gateways": []`.

```json
{
  "events": 5,
  "changes": 3,
  "alerts": 1,
  "errors": 0,
  "skipped_lines": 0,
  "period_start": "2026-12-22T12:00:00Z",
  "period_end": "2026-12-22T12:05:40Z",
  "duration_seconds": 340,
  "last_gateway": "198.51.100.1",
  "last_interface": "wlan0",
  "gateways": [
    {"gateway": "192.0.2.1", "periods": 2, "active_seconds": 309},
    {"gateway": "198.51.100.1", "periods": 2, "active_seconds": 31}
  ]
}
```

Notes:

- A metric-only change is not a flip; gateway or interface must change.
- If the default route disappears mid-watch, one `error` event is
  logged (not one per poll) and watching continues; when the route
  comes back, a `change` is logged if it differs from before.
- `--duration 0` (the default) watches until Ctrl+C. A negative
  duration or flip window is an error, not "forever".
- `--flip-count 0` disables flip alerts. An alert fires once when
  the threshold is reached, not on every later change while the
  window stays hot.

## Limits and known issues

- IPv4 only, and only the main routing table's `0.0.0.0/0` route.
  VPNs that install split-default routes (`0.0.0.0/1` +
  `128.0.0.0/1`) instead of replacing the default are invisible to
  gwflip, as are policy-routing tables. Known issue, not fixed yet.
- With several equal-metric default routes (ECMP), gwflip reports
  the first one; it does not model per-flow gateway selection.
- On Windows, if `route print` has no default, the `ipconfig`
  fallback reports the first adapter with a gateway, which may not
  be the one Windows would actually use. `ipconfig` labels are
  matched in English, so on a localized Windows the adapter name
  (and the fallback) may not resolve; the gateway from
  `route print` still does.
- `report` on a log that contains several watch sessions appended
  together attributes the gap between sessions to the last gateway
  of the earlier session, inflating its `active` time. One log file
  per watch session gives exact numbers. Known issue.
- Text logs are lossy for interface names containing spaces
  (`Ethernet 2`); use `--format jsonl` for logs you will `report` on.
- The Windows parsers are fixture-tested; gwflip has not yet been
  run on a live Windows machine.

## How it reads the route

- **Linux:** parses `/proc/net/route`, picks the up default route
  (`0.0.0.0/0`) with the lowest metric.
- **Windows:** parses `route print -4` (lowest-metric `0.0.0.0/0`
  route), then uses `ipconfig` to turn the outgoing interface IP into
  the adapter name. If `route print` has no default, it falls back to
  the first `ipconfig` adapter with a default gateway.

IPv4 only for now. Other operating systems return a clear error.

## Development

```bash
go test ./...
go vet ./...
GOOS=windows go build -o gwflip.exe .
```

The Windows parsers are pure functions over command output, so they are
covered by fixture tests that run on any OS.

## License

MIT
