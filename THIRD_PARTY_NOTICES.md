# Third-party notices

This repository publishes SITRON Voice source. Go resolves the dependencies below at their pinned versions in `go.mod` and verifies their checksums against `go.sum`. Dependency source and binary artifacts are distributed separately. The table identifies each module's license and points to any additional license or patent files in that module's source.

To obtain the corresponding source and its original notices, run `go mod download -json <module>@<version>` from this repository and open the directory in the returned `Dir` field. The pinned Diago source is available through `go mod download -json github.com/emiago/diago@v0.42.2`, which provides its MPL 2.0 covered source and `LICENSE.txt`. A separate distribution of binaries must account for the original notices and MPL 2.0 source availability for covered code. See Mozilla's [MPL 2.0 FAQ](https://www.mozilla.org/en-US/MPL/2.0/FAQ/).

| Module | Version | Root license | Additional files |
| --- | --- | --- | --- |
| `github.com/coder/websocket` | `v1.8.14` | ISC (`LICENSE.txt`) | — |
| `github.com/emiago/diago` | `v0.42.2` | MPL-2.0 (`LICENSE.txt`) | — |
| `github.com/emiago/dtls/v3` | `v3.0.0-20260122183559-8b8d23e359c0` | MIT (`LICENSE`) | `LICENSES/CC0-1.0.txt`, `LICENSES/MIT.txt` |
| `github.com/emiago/sipgo` | `v1.7.2` | BSD-2-Clause (`LICENSE`) | — |
| `github.com/go-audio/riff` | `v1.0.0` | Apache-2.0 (`LICENSE`) | — |
| `github.com/gobwas/httphead` | `v0.1.0` | MIT (`LICENSE`) | — |
| `github.com/gobwas/pool` | `v0.2.1` | MIT (`LICENSE`) | — |
| `github.com/gobwas/ws` | `v1.4.0` | MIT (`LICENSE`) | — |
| `github.com/google/uuid` | `v1.6.0` | BSD-3-Clause (`LICENSE`) | — |
| `github.com/icholy/digest` | `v1.2.0` | MIT (`LICENSE`) | — |
| `github.com/pion/datachannel` | `v1.6.2` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/dtls/v3` | `v3.1.5` | MIT (`LICENSE`) | `LICENSES/CC0-1.0.txt`, `LICENSES/MIT.txt` |
| `github.com/pion/ice/v4` | `v4.3.0` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/interceptor` | `v0.1.45` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/logging` | `v0.2.4` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/mdns/v2` | `v2.1.0` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/randutil` | `v0.1.0` | MIT (`LICENSE`) | — |
| `github.com/pion/rtcp` | `v1.2.16` | MIT (`LICENSE`) | `LICENSES/CC0-1.0.txt`, `LICENSES/MIT.txt` |
| `github.com/pion/rtp` | `v1.10.2` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/sctp` | `v1.10.3` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/sdp/v3` | `v3.0.19` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/srtp/v3` | `v3.0.12` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/pion/stun/v3` | `v3.1.6` | MIT (`LICENSE`) | `LICENSES/BSD-3-Clause.txt`, `LICENSES/CC0-1.0.txt`, `LICENSES/MIT.txt` |
| `github.com/pion/transport/v4` | `v4.0.2` | MIT (`LICENSE`) | `LICENSES/BSD-3-Clause.txt`, `LICENSES/MIT.txt` |
| `github.com/pion/turn/v5` | `v5.0.12` | MIT (`LICENSE`) | `LICENSES/CC0-1.0.txt`, `LICENSES/MIT.txt` |
| `github.com/pion/webrtc/v4` | `v4.2.16` | MIT (`LICENSE`) | `LICENSES/MIT.txt` |
| `github.com/wlynxg/anet` | `v0.0.5` | BSD-3-Clause (`LICENSE`) | — |
| `github.com/zaf/g711` | `v1.4.0` | BSD-3-Clause (`LICENSE`) | — |
| `golang.org/x/crypto` | `v0.48.0` | BSD-3-Clause (`LICENSE`) | `PATENTS` |
| `golang.org/x/net` | `v0.50.0` | BSD-3-Clause (`LICENSE`) | `PATENTS` |
| `golang.org/x/sync` | `v0.16.0` | BSD-3-Clause (`LICENSE`) | `PATENTS` |
| `golang.org/x/sys` | `v0.41.0` | BSD-3-Clause (`LICENSE`) | `PATENTS` |
| `golang.org/x/time` | `v0.14.0` | BSD-3-Clause (`LICENSE`) | `PATENTS` |
| `gopkg.in/hraban/opus.v2` | `v2.0.0-20230925203106-0188a62cb302` | MIT (`LICENSE`) | — |
