# Connecting your application

Use `go run ./cmd/voice-lab` for the network-isolated demonstration. It starts a transient TLS loopback listener and tests a synthetic inbound offer and hangup. The rest of this guide describes a separate, real gateway. It has no built-in accounts, browser application, firewall agent or directory.

## Service boundary

Run one gateway process per operator on a Unix host with a directly assigned public IPv4 address. A trusted HTTPS reverse proxy and a local authorization and media-policy service are required. The latter is called the adapter below. Do not expose either Unix socket to other users. Run the proxy and gateway under a dedicated identity or use equivalent socket isolation.

1. Prepare a private directory with mode 0700. Write a JSON configuration in a regular file with mode 0600. The file contains SIP credentials. Keep it outside source control. The gateway rejects symlinks, unknown fields, missing values and group or world file permissions.
2. Start the adapter first. Limit SIP media to your provider's documented networks and the configured RTP range. Ensure the adapter can grant and revoke temporary browser UDP access. Restrict outbound connectivity to your approved registrar and media peers.
3. Build with `go build -o voice-gateway ./cmd/voice-gateway`. Launching `./voice-gateway -config /absolute/path/to/voice.json` with valid settings and a ready adapter **attempts a real SIP registration**. No deployment or registration is performed by installing the module. Avoid unattended restart loops after authentication failure.
4. Expose only the two authenticated paths below. Stop with SIGTERM or SIGINT. The provider attempts a bounded unregister on graceful shutdown.

### JSON fields

| Key | Required value |
| --- | --- |
| Origin | Exact HTTPS browser origin, without a path or trailing slash |
| ListenSocket | Absolute path for the gateway HTTP Unix listener, created with mode 0600 |
| AdapterSocket | Different absolute path to the adapter HTTP Unix listener |
| SIPHost, SIPPort | Registrar DNS hostname and integer TLS port, often 5061 |
| User, Password | SIP user without domain and SIP password, both strings |
| BindIP | Local public IPv4 string used for ICE and SIP media |
| Peers | 1 to 64 canonical public IPv4 CIDR strings, /16 through /32, for provider signalling and media |
| ICEPort | Browser ICE-lite UDP port in 1024 through 65535 |
| RTPFirst, RTPLast | Separate provider media port range, even first and odd last, at least four ports in 1024 through 65535 |
| Outbound | Optional array of at most 100 exact E.164 destinations. Omitted or empty denies all outbound calls |

The service uses a verified SIP TLS connection and requires a provider that sends inbound INVITEs over that connection. It uses PCMA and secure SIP media. Public IPv4 and peer checks do not implement TURN, general NAT traversal or IPv6. A configuration that passes validation still requires operator-level interoperability testing.

## Private HTTP contract

All requests below are HTTP over **AdapterSocket** with host `local`. Return an empty HTTP 204 for success. Any other status, timeout or transport failure denies the operation. Redirects are disabled. Keep handlers fast, under two seconds. Never log cookies, SIP headers, SDP, raw request bodies or phone numbers.

| Method and path | Authentication | Operation |
| --- | --- | --- |
| GET /ready | Unix peer | Confirm policy storage and firewall control are available before registration |
| GET /session/check | Session cookie | Check active, unexpired operator session |
| GET /session/browser | Session cookie | Authorize use of the browser endpoint for that operator |
| POST /calls/lease | Session cookie | Enforce ownership, destination policy, quotas, deduplication and reservation |
| POST /lease | Unix peer | Apply temporary inbound ICE firewall rule, scoped to this instance and validated browser IP |

Issue `__Host-voice_session` from your own HTTPS application. Use a fresh 32-byte random value encoded with unpadded base64url (43 characters), Secure, HttpOnly, SameSite and Path=/, without Domain. Deny expiry and revocation immediately. Restrict the adapter socket by filesystem permissions and verify the peer locally.

The call lease JSON has keys `action`, `id`, `number`, `request_id` and `context`. On `acquire`, atomically reserve the generated call ID for the session. For an outbound call, check the exact destination and request ID and verify any supplied object against your own access policy. Context is null or an object with a positive safe integer `id` and `kind` equal to `contacts`, `companies` or `deals`. Inbound answers have an empty number and request ID and null context. Renewals and releases use the same call ID with empty number and request ID and null context. Permit `renew` only for an existing reservation of the same session and make `release` idempotent. Expire stale leases independently.

The firewall JSON has keys `action`, `id` and `peer`. Match the call ID to the existing lease. Apply `grant`, `refresh` or `revoke` only to that call's public IPv4 address and configured ICE UDP port. Acknowledge after enforcement. Use expiring rules even if the gateway disappears. The gateway refreshes about every four seconds and the local grant expires after fifteen seconds. Never install an unrestricted UDP rule.

## Browser signalling

Proxy GET `/api/voice/status` and WebSocket upgrade GET `/api/voice/socket` to **ListenSocket** over Unix HTTP. Terminate TLS at the proxy, forward the exact Origin and cookie, discard any client-provided `X-Voice-IP` and set exactly one such header from the verified peer IPv4. Never publish the unauthenticated internal diagnostic or readiness endpoints. Status returns `enabled`, optional capabilities and optional last failure. Only one WebSocket owns this gateway at a time.

Send a single JSON object per text frame. Wait for ICE gathering to finish before sending an offer. Use PCMA at 8 kHz, RTCP multiplexing and no trickle ICE. The gateway strips advertised candidate destinations and relies on incoming ICE checks from the validated peer. Acquire the microphone only for a user-initiated dial or answer.

- Outbound `dial` requires `number`, a fresh 16 to 80 character base64url `request_id`, and `offer` containing `type` set to `offer` and the SDP string in `sdp`. Optional `context` follows the lease schema.
- An inbound `call` event contains `id`, `direction` set to `inbound`, `state` set to `ringing` and the number. Use this exact ID as `call_id` in an `answer` command with an offer, or a `hangup` command without one. Never correlate calls solely by number.
- On `connected`, apply the returned `answer` to the peer connection. Include `"capabilities":["media"]` in dial or answer to request separate media updates. Confirm actual audio with local RTP statistics. Stop tracks and clear call state on `ended`, `failed` or disconnection. Never automatically repeat an uncertain dial.

## Embedding

The executable in [cmd/voice-gateway](cmd/voice-gateway/main.go) wires the exported Server, NewSIP, NewMediaAPI, NewPeerPacketConn, Provider and Coordination contracts. A custom AuthClient must route the session URL only to your protected local adapter and reject redirects. Implement OfferIncoming callbacks with one terminal decision and an independently cancellable Done signal. An AudioLeg reads and writes PCMA samples and must unblock on close. Optional MobileHandoff requires a provider-attested pairing key. The stock SIP adapter never invents such a key, so mobile transfer is disabled in this executable. The distribution simulator is independent and does not register operators or route live calls.
