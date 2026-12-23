# SITRON Voice

**An open, experimental Go gateway for browser-to-SIP voice.**

[Русский](README.ru.md) · [Adapter contract](ADAPTERS.md) · [MIT license](LICENSE)

SITRON Voice explores a small, explicit call-control layer around WebRTC, SIP and audio transport. Start with the runnable synthetic examples. Connect your application through a separate adapter.

> Experimental software. Local test results are evidence for the tested setup, not a production-readiness or latency guarantee.

## Quick start

Requires **Go 1.25 or newer**. The first run may download Go dependencies.

```sh
git clone https://github.com/oskukushkin/sitron-voice.git
cd sitron-voice
printf '%s\n' \
  '{"op":"presence","manager":"m1","device":"browser"}' \
  '{"op":"offer","call":"c1","mode":"queue"}' \
  | go run ./cmd/voice-sim
```

`voice-sim` reads JSONL from standard input and uses a virtual clock for reproducible timeouts. It opens no sockets.

Run the loopback gateway probe:

```sh
go run ./cmd/voice-lab
```

The lab uses an ephemeral loopback port and synthetic inbound WSS events. It needs no SIP credentials and does not place a provider call. Follow the command output for its result. This is a protocol probe, not a browser softphone.

Run the test suite:

```sh
go test -count=1 ./...
```

Tests exercise synthetic SIP/TLS and RTP/SRTP paths. They do not prove compatibility with your provider, network or audio hardware.

## Gateway integration

The gateway requires an explicit configuration file and a separate application adapter. It does not start without configuration. Prepare the configuration according to [ADAPTERS.md](ADAPTERS.md), then run:

```sh
go run ./cmd/voice-gateway -config ./voice.json
```

## Architecture

```text
Application / browser
        │ call control + WebRTC
        ▼
Voice bridge ── separate application/provider adapter
        │ SIP + audio transport
        ▼
SIP peer (synthetic in the local lab)
```

The bridge handles transport and explicit call decisions. Your adapter supplies authentication, authorization, routing, provider integration and any application records. See [ADAPTERS.md](ADAPTERS.md) before integrating a real service.

## Scope and limits

- Synthetic simulation and loopback probes are the starting point.
- A standalone repository does not include a complete hosted calling service or application UI.
- Provider credentials, public deployment, recording storage and business-system integration require separate setup and review.
- Browser media permissions, autoplay, codec support, NAT and firewall behavior depend on the target environment.
- A previous extended test had an unresolved failure. Its cause and a successful repeat were not established. Sustained-call stability is **not demonstrated** by that run.
- Do not infer universal browser support, production reliability or end-to-end delay from a local pass.

## Support

Report reproducible problems through [GitHub Issues](https://github.com/oskukushkin/sitron-voice/issues). Include the Go version, operating system, command, expected result and a sanitized log. Never attach credentials, private call data or customer recordings. No support SLA is offered.

Own code is released under the [MIT license](LICENSE). Dependency notices are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
