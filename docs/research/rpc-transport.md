# RPC and streaming transport for Monarch's client/scheduler/worker protocol

**Ticket:** meechdw/monarch#7 (Wayfinder research) **Date:** 2026-12-31 **Scope:** Linux-only, Go,
content-addressed distributed build system. Monarch defines its own protocol; there is no Bazel
wire-interop requirement. Artifacts move through S3-backed CAS, not through scheduler RPC payloads.
Local mode runs client, scheduler, and worker roles in one process.

## Recommendation

**Use ConnectRPC (`connectrpc.com/connect/v2`) with Protocol Buffers and `buf` over Go's standard
`net/http`, serving the Connect protocol over HTTP/2 with TLS/mTLS for the distributed control
plane.**

- **Worker → scheduler:** one long-lived bidirectional streaming RPC (`WorkerSession`) for action
  dispatch, dispatch acknowledgements, cancellation, lease heartbeats, and small result metadata.
  Carry logs on a separate stream/RPC so log backpressure cannot delay cancellation or heartbeats.
- **Client → scheduler:** unary `SubmitBuild`/`CancelBuild` plus a server-streaming `WatchBuild` for
  progress and log events, with a monotonic event cursor for reconnect/replay.
- **Local mode:** dispatch through `connectinprocess` so local and distributed modes share the same
  generated clients/handlers, interceptors, error semantics, and streaming backpressure without a
  loopback socket ([Connect in-process transport][connect-inprocess]).
- **If a deployment path cannot carry HTTP/2 bidirectional streams:** enable Connect's WebSocket
  transport for the affected bidi RPC (HTTP/1.1 upgrade) rather than inventing a custom protocol
  ([Connect protocol][connect-protocol], [connect-go v2.2.0][connect-v2-2]).
- **Keep correctness in protocol state, not connection state:** leases, attempt IDs/epochs, and
  idempotent result reporting must survive stream loss and scheduler/worker restarts.

Connect handlers also speak gRPC and gRPC-Web, and `connect-go` validates against an extended
version of Google's gRPC interoperability suite ([connect-go README][connect-readme], [Connect gRPC
compatibility][connect-grpc-compat]). Choosing Connect does not lock Monarch out of gRPC clients;
gRPC is a close second if the team prioritizes its mature built-in load balancing, health checking,
reflection, keepalive, and retry stack and can guarantee HTTP/2 end-to-end.

## Why this fits Monarch

Monarch's control plane has five workloads with different shapes:

| Workload            | Shape                                                              | Durability/reconnect requirement                                                                      |
| ------------------- | ------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------- |
| Action dispatch     | Scheduler → worker, correlated request/ack                         | Must be retried/reassigned if worker/stream is lost; attempts need idempotency.                       |
| Lease heartbeat     | Worker → scheduler, small, frequent                                | Lease TTL is authoritative; missed heartbeats must expire the lease even if TCP is still open.        |
| Cancellation        | Client → scheduler → worker, latency-sensitive                     | Must not sit behind large log payloads; worker must kill the action and report terminal state.        |
| Log/event streaming | Worker → scheduler → clients, bulk, ordered per stream             | Bounded backpressure, replay/cursor after disconnect; potentially much larger than control messages.  |
| Result reporting    | Worker → scheduler, small metadata (digests, exit status, timings) | Must be acknowledged/idempotent; late results from expired leases must not overwrite a newer attempt. |

All of these are small-to-medium structured messages except log chunks; build artifacts live in
S3-backed CAS. That means raw throughput is not the deciding factor. Bidirectional streaming, typed
schemas, debuggability, auth hooks, and low operational overhead matter more.

## Comparison

Legend: ✅ native/first-class, ◐ possible with application or extra components, ❌ poor/not built
in.

| Criterion                             | gRPC (grpc-go)                     | ConnectRPC (connect-go)                     | HTTP/JSON + streaming               | WebSocket                         | SSE                       | NATS/JetStream                      |
| ------------------------------------- | ---------------------------------- | ------------------------------------------- | ----------------------------------- | --------------------------------- | ------------------------- | ----------------------------------- |
| Bidi streaming                        | ✅ HTTP/2 streams                  | ✅ HTTP/2; ◐ WebSocket fallback on HTTP/1.1 | ◐ custom over HTTP/2 only           | ✅ message frames                 | ❌ server→client only     | ◐ subjects/streams, not RPC streams |
| Action dispatch + result RPC          | ✅ unary/bidi                      | ✅ unary/bidi                               | ◐ hand-rolled endpoints             | ◐ hand-rolled envelope            | ❌                        | ◐ request/reply + queues            |
| Lease heartbeats                      | ✅ messages or unary               | ✅ messages or unary                        | ◐ hand-rolled                       | ◐ app messages                    | ❌                        | ◐ publish/subject                   |
| Cancellation propagation              | ✅ HTTP/2 RST + context            | ✅ context/stream close + message           | ◐ app protocol or connection close  | ◐ app message only                | ❌                        | ◐ app-level subject only            |
| Log/event streaming                   | ✅ server/client stream            | ✅ server/client/bidi stream                | ✅ chunked/NDJSON (hand-rolled)     | ✅ framed messages                | ✅ `text/event-stream`    | ✅ pub/sub / consumers              |
| Schema + Go codegen                   | ✅ protobuf + `protoc-gen-go-grpc` | ✅ protobuf + `protoc-gen-connect-go`       | ◐ OpenAPI/JSON Schema or manual     | ◐ manual/protobuf envelope        | ◐ manual                  | ◐ manual payload schema             |
| HTTP/1.1-friendly unary/server stream | ❌ HTTP/2 required                 | ✅                                          | ✅                                  | ◐ upgrade handshake               | ✅                        | N/A                                 |
| HTTP/2-only bidi                      | ✅                                 | ✅ (or HTTP/1.1 WS fallback)                | ◐                                   | —                                 | —                         | —                                   |
| Stdlib `net/http` integration         | ❌ separate server/transport stack | ✅ same `http.Server`/`http.Handler`        | ✅                                  | ◐ upgrade/hijack                  | ✅                        | ❌ separate broker                  |
| Proxies/L7 load balancers             | ◐ HTTP/2-aware proxy/LB required   | ✅ HTTP/1.1/2, no trailers; WS fallback     | ✅ HTTP semantics, custom streaming | ◐ upgrade support/sticky sessions | ◐ proxy buffering caveats | ❌ broker connectivity              |
| TLS/mTLS + token auth                 | ✅ credentials + interceptors      | ✅ stdlib TLS + middleware/interceptors     | ✅ stdlib                           | ◐ handshake/middleware            | ✅ stdlib                 | ◐ NATS auth/TLS                     |
| Operational footprint                 | One binary; framework stack        | One binary; stdlib transport                | One binary; most protocol code      | One binary; protocol code         | One binary; protocol code | Extra stateful server/cluster       |
| In-process/local mode                 | ◐ test-oriented `bufconn`          | ✅ official `connectinprocess` transport    | ✅ direct calls                     | ❌ socket-like                    | ❌                        | ❌ broker                           |

## Option-by-option analysis

### gRPC

**Strengths.** gRPC defines four method kinds: unary, server streaming, client streaming, and
bidirectional streaming. The two directions of a bidi stream are independent and may be read/written
in any order, with ordering preserved within each stream ([gRPC core concepts][grpc-core]). It runs
over HTTP/2 with length-prefixed messages, `grpc-timeout` deadlines, and status/trailers ([gRPC over
HTTP/2 spec][grpc-protocol]). Deadline and cancellation semantics are built into the model: clients
can set a deadline, servers see it and automatically cancel when it passes, and either side can
cancel an RPC immediately ([gRPC core concepts][grpc-core], [gRPC deadlines][grpc-deadlines]).
gRPC-Go also provides keepalive PINGs, health checking, reflection, client-side load-balancing
policies, and declarative retry policies ([keepalive guide][grpc-keepalive], [health
checking][grpc-health], [reflection][grpc-reflection], [load balancing][grpc-lb], [retry
guide][grpc-retry]).

**Go ergonomics and codegen.** gRPC-Go generates protobuf messages and gRPC stubs from `.proto`
files using `protoc-gen-go` and `protoc-gen-go-grpc` ([gRPC Go quickstart][grpc-go-quickstart]). It
is mature and widely adopted; the current release is v1.86.0 (2026-12-11) ([grpc-go
v1.86.0][grpc-go-release]). The cost is a separate RPC runtime and transport stack: client channels,
resolvers, load-balancing policies, and service-config machinery are gRPC-specific rather than
`net/http`.

**Auth.** gRPC has built-in TLS, optional client certificates for mTLS, and token-based auth via
per-RPC credentials/metadata; server interceptors enforce token validation ([gRPC auth
guide][grpc-auth], [grpc-go auth docs][grpc-go-auth]). This maps cleanly onto scheduler/worker mTLS
and client bearer tokens.

**Proxies, load balancers, and operational costs.** gRPC traffic is HTTP/2 end-to-end. gRPC-Go
supports plaintext HTTP `CONNECT` proxies via `HTTPS_PROXY`/`NO_PROXY` and relies on TLS for
end-to-end security; L4 proxies can tunnel it, but L7 HTTP/1.1 proxies cannot carry gRPC without
HTTP/2-aware handling ([grpc-go proxy docs][grpc-go-proxy], [gRPC over HTTP/2 spec][grpc-protocol]).
gRPC-Go's client-side load balancing gets addresses from a name resolver and maintains subchannels;
default is `pick_first`, with `round_robin` available through service config ([custom load
balancing][grpc-lb]). Long-lived streams need coordinated HTTP/2 keepalive settings: clients default
to keepalive disabled, and servers enforce a minimum ping interval and may terminate connections
with `too_many_pings` ([keepalive guide][grpc-keepalive], [grpc-go keepalive
docs][grpc-go-keepalive]). Streams that break lose unsent data and fail the in-flight RPC
([keepalive guide][grpc-keepalive]), so Monarch still needs application-level lease and replay
logic.

**Verdict:** technically excellent for the worker session, with the most mature streaming/RPC
semantics. The main drawbacks for Monarch are HTTP/2-only deployment requirements, the larger
gRPC-specific stack, and no official production in-process transport comparable to
`connectinprocess` (gRPC provides test-oriented in-process listeners such as `bufconn` rather than a
production transport abstraction) ([grpc-go `bufconn`][grpc-bufconn]).

### ConnectRPC

**Strengths.** Connect is protobuf RPC implemented on Go's standard library HTTP stack. A single
Connect handler/client speaks three wire protocols — Connect, gRPC, and gRPC-Web — over HTTP/1.1 or
HTTP/2, including streaming, headers, trailers, and structured error details ([connect-go
README][connect-readme], [Connect gRPC compatibility][connect-grpc-compat]). The Connect protocol
itself is deliberately plain HTTP: unary RPCs are JSON or proto request/response bodies with
meaningful HTTP status codes; streaming RPCs use framed messages; it does **not** use HTTP trailers
at all, and streaming errors are encoded at the end of the response body ([Connect
protocol][connect-protocol]). Unary RPCs are callable with `curl` and JSON without extra tooling
([Connect protocol][connect-protocol]).

Streaming support covers all four RPC shapes. Over HTTP, bidirectional streaming requires HTTP/2
while unary/server/client streaming also work over HTTP/1.1; optional WebSocket streaming covers
client-streaming and bidirectional streaming when HTTP request streaming is unavailable ([Connect
protocol][connect-protocol], [Connect Go streaming][connect-streaming]). connect-go v2.2.0
(2026-12-09) added that WebSocket transport using one WebSocket per RPC, with HTTP/1.1 handshake
only (RFC 8441 WebSockets over HTTP/2 are explicitly not supported) ([connect-go
v2.2.0][connect-v2-2], [Connect deployment docs][connect-deployment]).

**Go ergonomics and codegen.** Connect uses Protobuf plus `buf`/`protoc-gen-connect-go`, generated
clients/servers are idiomatic Go functions taking `context.Context` and protobuf messages, and
handlers mount on an ordinary `http.ServeMux` beside `/healthz`, pprof, or metrics handlers
([connect-go v2 guide][connect-v2-guide], [connect-go README][connect-readme]). v2 (current stable
module `connectrpc.com/connect/v2`) splits the core from HTTP into `connecthttp`, protobuf codecs
into `connectproto`, and adds `connectinprocess`; v1 remains supported for fixes/security
([connect-go v2 guide][connect-v2-guide], [connect-go README][connect-readme]). The v2 core no
longer imports `net/http`, streams are testable interfaces, interceptors surround the whole call
(including before request decoding, which makes auth safe), and generated signatures are simpler
than v1's generic wrappers ([connect-go v2 guide][connect-v2-guide], [Connect
interceptors][connect-interceptors]). Connect v2 requires `google.golang.org/protobuf` APIv2 and
supports the two most recent Go major releases; the repo's Go 1.27.5 is fine ([connect-go
README][connect-readme]). Because v2 is a major-version change, check that any third-party ecosystem
package you adopt has a v2-compatible release; the migration guide tracks the first v2 releases of
the health, reflection, validation, and observability packages ([connect-go v2
migration][connect-v2-migration]).

**Auth.** Since transport is `net/http`, TLS and mTLS are configured with standard
`http.Server.TLSConfig`/`http.Transport.TLSClientConfig`. Authentication can run as HTTP middleware
or as a Connect server interceptor; server interceptors run before Connect reads or decodes the
request body, and `connectrpc.com/authn` provides HTTP middleware helpers ([Connect
interceptors][connect-interceptors]). Headers/trailers are ordinary HTTP metadata exposed through
`CallInfo` ([Connect headers & trailers][connect-headers]). For WebSocket RPCs, HTTP middleware only
sees the handshake, so auth must also be enforced in an interceptor or handler. ([Connect deployment
docs][connect-deployment]).

**Errors.** Connect uses the same 16 error codes and semantics as gRPC, with protobuf error details
and a protocol-neutral Go API; unary Connect errors use human-readable JSON and inferred HTTP status
codes, while streaming errors go in the final response envelope ([Connect errors][connect-errors],
[Connect protocol][connect-protocol]).

**Proxies, load balancers, and operational costs.** Connect unary and server-streaming RPCs use
ordinary HTTP/1.1 or HTTP/2, with no trailer dependence; standard proxies and load balancers can
route them if configured not to buffer streams and not to apply short whole-request timeouts
([Connect protocol][connect-protocol], [Connect deployment docs][connect-deployment]). HTTP/2 bidi
still requires every proxy to support HTTP/2 end-to-end; the Connect docs explicitly warn that
streaming demands "excellent proxies" and recommend keeping streams short-lived ([Connect Go
streaming][connect-streaming]). Connect's WebSocket fallback avoids that requirement on
HTTP/1.1-only paths (at the cost of a separate upgrade handshake and header allowlist configuration;
handshake is HTTP/1.1 only) ([Connect deployment docs][connect-deployment]). Because Connect is just
`net/http`, deployment needs one Go binary and no broker or custom proxy.

**Important streaming pitfalls.** `net/http` `ReadTimeout`/`WriteTimeout` apply to the entire
operation, even streaming calls; use separate HTTP servers/clients for unary vs streaming or choose
timeouts carefully, and be aware that Go has no built-in idle timeout on a connection ([Connect
deployment docs][connect-deployment]). Connect does not limit message size by default; set
`WithReadMaxBytes` per message and wrap handlers with `http.MaxBytesHandler` for a total stream
bound ([Connect deployment docs][connect-deployment]). Security out of the box requires explicit
TLS/mTLS configuration and message limits.

**Verdict:** best overall fit. It gives typed protobuf RPC and bidi streaming like gRPC, keeps
deployment inside Go's HTTP stack, provides HTTP/1.1 + WebSocket escape hatches for awkward
networks, makes unary calls curl-debuggable, and has an official in-process transport for local
mode. The main trade-offs are reliance on a newer v2 API and less built-in infra (no built-in client
load balancing/retry/keepalive policy engine like gRPC's; keepalives and retries are application or
`net/http` concerns).

### Plain HTTP/JSON with streaming

**Strengths.** Lowest conceptual and dependency overhead: `net/http` handles routing, TLS, and JSON;
any HTTP client can call it; NDJSON/chunked responses or long-polling are easy to inspect. Unary
JSON endpoints are trivially testable.

**Streaming and semantics.** Go servers can flush chunks through `http.ResponseController.Flush` or
`http.Flusher`; HTTP/2 permits concurrent request/response streams ([Go
`ResponseController`][go-responsecontroller], [RFC 9113 HTTP/2][rfc9113]). For HTTP/1.1, Go's server
by default consumes any unread request body before writing the response; full-duplex HTTP/1.1
requires `ResponseController.EnableFullDuplex`, while HTTP/2 always permits concurrent reads and
writes ([Go `ResponseController`][go-responsecontroller]). Every RPC concern becomes application
protocol design: message framing, request/response correlation, error envelope, cancellation,
deadlines, stream resume cursors, heartbeats, backpressure, and versioning. JSON has no native
protobuf-style field-number compatibility or generated RPC client/server; schema checking requires
separately maintaining OpenAPI/JSON Schema or hand-written Go types. Server push/event replay via
SSE is possible, but bidi worker sessions need either HTTP/2 full-duplex with a custom framing
protocol or splitting control/cancel/heartbeat into separate HTTP calls.

**Verdict:** good for a small read-only status/health/debug API, or as a secondary human-facing
endpoint. It is credible for unary + server-streaming only if the team accepts building and
versioning its own RPC semantics. Connect already exposes unary JSON + HTTP status codes for `curl`
debugging without giving up schema/codegen, so plain HTTP/JSON has little advantage as the primary
protocol.

### WebSocket

**Strengths.** WebSocket is a standard full-duplex message stream over a single TCP connection: an
HTTP-compatible opening handshake followed by frame-based two-way messaging, with ping/pong and
close frames ([RFC 6455][rfc6455]). It works over HTTP/1.1 infrastructure and has mature Go
implementations; connect-go v2.2 uses `github.com/coder/websocket` for its WebSocket transport
([connect-go go.mod][connect-go-gomod]). It is a natural fit for a worker session if HTTP/2 bidi is
not available.

**Costs.** WebSocket is only a transport: it has no RPC schema, method routing, status/error model,
request metadata/trailers, or flow-control semantics at the RPC level. A custom implementation must
define message enums, correlation IDs, heartbeats, cancellation, reconnect/resume, backpressure, and
schema versioning itself. Browser-oriented security/origin rules and handshake header limits matter
if a browser client ever exists; Connect's implementation handles those by moving RPC headers into
the first WebSocket message and requiring explicit header/origin allowlists, and by authenticating
in an interceptor or handler because HTTP middleware sees only the handshake ([Connect deployment
docs][connect-deployment]). WebSockets over HTTP/2 (RFC 8441) exist ([RFC 8441][rfc8441]) but
Connect's WebSocket transport does not support them; handshake is HTTP/1.1 only ([Connect deployment
docs][connect-deployment]). Proxies/LBs must pass the HTTP Upgrade and avoid short idle timeouts;
Envoy documents WebSocket as upgrade support ([Envoy HTTP upgrades][envoy-upgrades]).

**Verdict:** excellent as the _transport_ Connect already provides for bidi RPCs on HTTP/1.1-only
paths. Not the best choice as a bespoke application protocol: that recreates Connect's framing,
error, and schema work without its generated tooling.

### Server-Sent Events (SSE)

**Strengths.** SSE is a simple server→client stream over HTTP using `text/event-stream`, UTF-8 text,
event IDs, and reconnection built into the browser `EventSource` model; clients send `Last-Event-ID`
on reconnect, and a `retry` field controls reconnection delay ([WHATWG server-sent
events][whatwg-sse]). It is easy to proxy as ordinary HTTP and trivially consumed by browsers or
simple clients.

**Limits.** SSE is strictly one-way server→client; worker dispatch, heartbeats, cancellation, and
result reporting still need other HTTP requests. It is text/UTF-8 only, so binary payloads require
base64/JSON encoding; there is no RPC method/error/schema layer; and proxies can buffer event
streams unless configured otherwise (same streaming-proxy caveat as Connect's docs describe for HTTP
streams ([Connect Go streaming][connect-streaming])). It can be a good optional lossy log-tail
endpoint for a future browser UI, but it cannot serve as Monarch's control-plane protocol.

**Verdict:** not a candidate for the scheduler protocol; useful only as a complementary
browser/read-only event feed.

### Other credible options

- **NATS / JetStream.** NATS is a subject-based pub/sub system with request/reply and queue groups;
  core NATS is ephemeral at-most-once (no storage or acknowledgements), while JetStream adds
  persistence, consumers, acknowledgements, and at-least-once redelivery ([NATS core
  concepts][nats-core], [JetStream][nats-jetstream]). NATS has its own auth/accounts/TLS
  configuration ([NATS auth][nats-auth]) and a mature Go client ([nats.go][nats-go]). It is credible
  if Monarch later needs durable worker queues or scheduler-core decoupling, but it adds a stateful
  broker/cluster to a system that otherwise has only its own roles, and it does not provide typed
  RPC streaming, error/trailer semantics, or lease correctness by itself; dispatch, cancellation,
  heartbeats, and idempotent results still have to be designed as subjects/messages. Treat it as an
  optional scale-out layer, not the default control plane.
- **General-purpose message brokers (Kafka, RabbitMQ/AMQP, Redis Streams).** Same category as NATS
  but with different durability/ordering/operational trade-offs; they are stream/queue systems, not
  RPC frameworks, so request/response correlation, cancellation, and result acknowledgement remain
  application concerns, and they add a separate stateful service to operate. Not a better fit for
  Monarch's low-latency control plane than an in-process HTTP RPC stack; could be revisited only if
  durable, replayable work queues become a hard requirement.
- **Twirp.** Protobuf over HTTP POST (proto or JSON), simple `net/http`-based Go codegen, works on
  HTTP/1.1 and JSON ([Twirp README][twirp-readme]). Its wire protocol is defined only as a single
  request/response per POST with no streaming RPCs ([Twirp wire protocol][twirp-spec]), so it cannot
  carry worker sessions, log streams, or heartbeats without bolting on SSE/WebSocket separately.
  Connect dominates it for Monarch's requirements.
- **Cap'n Proto RPC.** Rich object-capability RPC with promise pipelining and bidirectional
  capabilities ([Cap'n Proto RPC][capnp-rpc]), but Monarch has no capability-pipelining requirement,
  it is not HTTP-based (proxy/L7 ecosystem is much smaller), and the Go implementation's latest
  module is still `v3.1.0-alpha.2` ([capnp Go package][capnp-go]). Not a fit for a Go-only build
  system that benefits from standard HTTP operations.
- **JSON-RPC 2.0 / Go `net/rpc` / custom framed TCP/QUIC.** JSON-RPC 2.0 is transport-agnostic and
  defines only request/response/notification objects, with no streaming ([JSON-RPC 2.0][jsonrpc]).
  Go's `net/rpc` is explicitly frozen with no new features ([net/rpc][go-netrpc]). A custom framed
  TCP/QUIC protocol gives maximum control but means implementing framing, auth, retries, proxies,
  versioning, and observability from scratch. None of these improves on Connect/gRPC for Monarch.

## Recommended protocol shape

These choices apply to either Connect or gRPC; they matter more than the wire encoding.

### Service and message sketch

```protobuf
package monarch.v1;

service Scheduler {
  rpc SubmitBuild(SubmitBuildRequest) returns (SubmitBuildResponse);
  rpc CancelBuild(CancelBuildRequest) returns (CancelBuildResponse);
  rpc WatchBuild(WatchBuildRequest) returns (stream BuildEvent);
  rpc WorkerSession(stream WorkerMessage) returns (stream SchedulerMessage);
}

service WorkerLogs {
  // Separate from WorkerSession so log flow control cannot block control messages.
  rpc PublishLogs(stream LogChunk) returns (PublishLogsResponse);
}
```

- `WorkerSession` is opened **by the worker dialing the scheduler**. The scheduler sends
  `DispatchAction{attempt_id, lease_epoch, action_digest, inputs, cas_location, ...}` over the
  stream; the worker sends `DispatchAck` and periodic
  `LeaseHeartbeat{worker_id, session_id, attempts, progress}`. The scheduler sends
  `CancelAction{attempt_id, lease_epoch, reason}`. Results can be a final `ActionResult` message on
  the session stream or a separate unary `CompleteAction` RPC; prefer an acknowledged, idempotent
  call/message keyed by `(attempt_id, lease_epoch)` so a dropped stream does not lose completion.
- Keep `attempt_id`/`lease_epoch` in every dispatch/cancel/result message. Ignore late results or
  cancellations for stale epochs; workers ignore dispatches/cancels for stale epochs. Because
  outputs are content-addressed, duplicate execution/upload is safe, but scheduler state must still
  reject stale completion after a retry.
- **Do not rely on TCP liveness for leases.** Explicit heartbeat messages refresh leases with a TTL;
  losing the stream may shorten the wait for reassignment but the TTL remains the source of truth.
  Use persistent worker identity + session ID so reconnects can be reconciled and old sessions
  invalidated.
- **Separate control from logs.** A single ordered stream carrying large log chunks can delay
  cancellation/heartbeat messages through HTTP/2 flow control and application ordering. Keep control
  messages tiny; stream logs on a separate RPC/stream with bounded chunks, sequence numbers, and
  acks or upload to S3 CAS and send only references. For clients, use server streaming for
  `WatchBuild`; put a monotonic event sequence number on every event so a reconnecting client can
  pass `after_sequence`. Bound per-client buffering; slow clients should be disconnected with a
  resumable cursor rather than blocking scheduler fan-out.
- **Cancellation is explicit plus connection-scoped.** Client `CancelBuild` marks the build/action
  canceled; scheduler sends `CancelAction` for leased actions. Worker cancels the action's `context`
  (killing the sandbox) on that message or stream teardown, then reports canceled status if the
  channel is still usable. Scheduler also handles the case where the worker has already died.
- **Authentication/authorization.** Use mTLS between scheduler and workers (worker identity from
  client certificate) and token auth for user clients (Authorization metadata), with per-RPC
  authorization in interceptors: a worker may only heartbeat/complete/cancel its own leases; a
  client may only watch/cancel its own builds. In Connect, configure stdlib TLS/mTLS and enforce
  auth in a server interceptor so it works for all protocols including WebSocket; reject
  unauthenticated calls before decoding requests ([Connect interceptors][connect-interceptors]).

### Schema and versioning

- Use proto3/protobuf with additive evolution: never reuse field numbers, reserve removed tag
  numbers and names, and avoid changing field types; these are the core protobuf compatibility rules
  ([protobuf best practices][protobuf-best-practices], [proto3 language guide][protobuf-proto3]).
  Enforce them in CI with `buf lint` and `buf breaking`; Buf's breaking check supports baselines
  from Git/BSR/archives and categories such as `FILE`, `PACKAGE`, `WIRE`, and `WIRE_JSON` ([Buf
  breaking docs][buf-breaking], [Buf generate docs][buf-generate]).
- Version the protobuf package (`monarch.v1`) and add a `protocol_major`/capability handshake in
  `WorkerHello`; keep N/N-1 compatibility. A long-lived worker stream can outlive a scheduler or
  worker upgrade, so add capability flags (e.g., log chunk compression, result dedup) rather than
  inferring features from transport or binary version. For a breaking wire change, add a new package
  version (`monarch.v2`) and drain old sessions before removing v1.
- Prefer binary protobuf on the wire; Connect's JSON codec is useful for `curl` debugging and
  protobuf JSON mapping is well-defined, but binary avoids JSON edge cases and overhead ([Connect
  serialization docs][connect-serialization], [Connect protocol][connect-protocol]).
- Use structured error details (e.g., retry/backoff hints) instead of ad hoc strings; both gRPC and
  Connect support protobuf error details ([Connect errors][connect-errors], [gRPC status
  codes][grpc-status]). Note that `connect-go` only serializes explicit error messages, and
  unhandled Go errors become `unknown` without leaking internal text ([Connect
  errors][connect-errors]).

### Go code generation and ergonomics

- Generate both message and RPC code with `buf generate`/`protoc`: `protoc-gen-go` plus
  `protoc-gen-connect-go` for Connect ([connect-go v2 migration][connect-v2-migration]), or
  `protoc-gen-go` plus `protoc-gen-go-grpc` for gRPC ([gRPC Go quickstart][grpc-go-quickstart]).
  Commit generated code or generate in CI consistently; use `buf` to lint/break-check schemas and
  run remote/local plugins ([Buf generate docs][buf-generate]).
- Connect v2 generated handlers are plain Go methods over protobuf messages, and streams expose
  `Send`/`Receive`/`CloseSend` with one active send and one active receive permitted concurrently
  ([connect-go v2 guide][connect-v2-guide]). Use one goroutine for receiving and one for sending on
  `WorkerSession`; do not block both in the same loop.
- For local mode, instantiate the same `connect.Server` handlers and connect a generated client
  through `connectinprocess`; this preserves interceptors, headers/trailers, remote error marking,
  streaming backpressure (unbuffered channels), and message copying without networking ([Connect
  in-process transport][connect-inprocess]).

### Proxies, load balancers, and transport operations

- **TLS/mTLS over HTTP/2 is the default path**: it satisfies Connect bidi's HTTP/2 requirement and
  avoids h2c. Go's `net/http` supports HTTP/2 over TLS by default; for internal plaintext h2c,
  enable `http.Protocols.SetUnencryptedHTTP2(true)` on both server and client, noting that Go does
  not support the deprecated HTTP/1.1 `Upgrade: h2c` flow ([Connect streaming
  docs][connect-streaming], [Connect deployment docs][connect-deployment]).
- **If proxies/LBs terminate or downgrade to HTTP/1.1**, unary and server-streaming RPCs still work
  over HTTP/1.1 with Connect; for bidi worker sessions, enable Connect's WebSocket transport or
  place an HTTP/2-capable L7 proxy in front. For gRPC, HTTP/2 must be preserved end-to-end and
  proxies must understand gRPC/trailers; gRPC-Go's HTTP CONNECT proxy support is plaintext CONNECT
  only, with TLS end-to-end ([grpc-go proxy docs][grpc-go-proxy]).
- **Disable proxy buffering and short idle/read/write timeouts for streaming paths.** In Go, server
  `ReadTimeout`/`WriteTimeout` cover the entire stream duration; use separate HTTP servers/clients
  for unary vs streaming or manage deadlines per request, and configure heartbeat/keepalive
  intervals below infrastructure idle timeouts ([Connect deployment docs][connect-deployment], [gRPC
  keepalive guide][grpc-keepalive]).
- **Load balancing is a scheduling-state problem too.** A worker session must stay pinned to the
  scheduler that owns its leases, or lease state must be shared/consistent across schedulers. A
  stateless L7 round-robin in front of multiple schedulers would break that; use worker/session
  affinity or a single scheduler endpoint until lease ownership is designed for HA. Transport choice
  does not solve this.
- **Limits:** configure Connect `WithReadMaxBytes` (per message) and a total stream limit; gRPC has
  its own message-size defaults/options; keep all control messages small and enforce maximum log
  chunk sizes ([Connect deployment docs][connect-deployment]).

### Operational complexity

Connect has the smallest footprint: one Go binary, standard `net/http` server/client, TLS/mTLS,
middleware, pprof/metrics, and health endpoints on the same mux; plus optional gRPC-compatible
health/reflection packages ([connect-go README][connect-readme]). gRPC also has one binary but a
separate RPC server/transport/LB/resolver stack and HTTP/2-aware proxy requirements. Custom
WebSocket/HTTP-JSON protocols have the same binary footprint but shift framing/error/ordering/
reconnect/versioning work into Monarch's code. NATS adds a broker/cluster to deploy, monitor,
secure, and upgrade, and still requires Monarch to implement leases/idempotency. On balance,
Connect + protobuf + buf gives the best ratio of protocol capability to operational burden for
Monarch.

## Decision triggers / when to revisit

- **Choose gRPC instead** if the team wants gRPC's built-in client LB/retry/health/reflection stack
  more than `net/http` simplicity, can guarantee HTTP/2 end-to-end (TLS ALPN or managed gRPC L7
  proxies), and does not need Connect's in-process production transport or HTTP/1.1 WebSocket
  fallback. The protobuf schema and message design can remain largely shared.
- **Enable Connect WebSocket transport** for `WorkerSession` only if a deployment path cannot carry
  HTTP/2 bidi; remember it is HTTP/1.1-handshake only, has an origin/header allowlist, and requires
  interceptor auth ([connect-go v2.2.0][connect-v2-2], [Connect deployment
  docs][connect-deployment]).
- **Split server-streaming into unary polling** only as a last resort for extremely constrained
  proxies; it complicates ordering/resume and adds latency. Connect server streaming already works
  over HTTP/1.1.
- **Add NATS/JetStream** only if Monarch needs durable worker queues or scheduler-core decoupling
  independent of RPC; keep the protobuf schema and lease/idempotency semantics transport-neutral so
  a future broker layer does not leak into domain state ([JetStream][nats-jetstream]).

## Versions checked (2026-12-31)

- gRPC-Go v1.86.0, released 2026-12-11 ([release][grpc-go-release]).
- connect-go v2.2.0, released 2026-12-09 ([release][connect-v2-2]); v2 module is stable and v1 is
  still maintained ([connect-go README][connect-readme]).
- `buf` v1.76.0 (2026-12-03), via Go module proxy.
- `nats.go` v1.56.0 (2026-11-17); `coder/websocket` v1.8.17 (2026-12-18); Go 1.27.5 in this repo's
  `go.mod`.

## Primary sources

- Connect protocol: <https://connectrpc.com/docs/protocol/>
- Connect Go docs: [streaming](https://connectrpc.com/docs/go/streaming/),
  [deployment & h2c](https://connectrpc.com/docs/go/deployment/),
  [in-process transport](https://connectrpc.com/docs/go/in-process-transport/),
  [interceptors](https://connectrpc.com/docs/go/interceptors/),
  [errors](https://connectrpc.com/docs/go/errors/),
  [gRPC compatibility](https://connectrpc.com/docs/go/grpc-compatibility/),
  [serialization & compression](https://connectrpc.com/docs/go/serialization-and-compression/)
- connect-go repository and v2 design: [README](https://github.com/connectrpc/connect-go),
  [v2 guide](https://github.com/connectrpc/connect-go/blob/main/docs/v2-guide.md),
  [v2 migration](https://github.com/connectrpc/connect-go/blob/main/docs/v2-migration.md),
  [go.mod](https://github.com/connectrpc/connect-go/blob/main/go.mod),
  [v2.2.0 release](https://github.com/connectrpc/connect-go/releases/tag/v2.2.0)
- gRPC docs: [core concepts](https://grpc.io/docs/what-is-grpc/core-concepts/),
  [deadlines](https://grpc.io/docs/guides/deadlines/), [auth](https://grpc.io/docs/guides/auth/),
  [keepalive](https://grpc.io/docs/guides/keepalive/),
  [status codes](https://grpc.io/docs/guides/status-codes/),
  [retry](https://grpc.io/docs/guides/retry/),
  [health checking](https://grpc.io/docs/guides/health-checking/),
  [reflection](https://grpc.io/docs/guides/reflection/),
  [custom load balancing](https://grpc.io/docs/guides/custom-load-balancing/),
  [Go quickstart](https://grpc.io/docs/languages/go/quickstart/)
- gRPC-Go source/docs:
  [HTTP/2 protocol](https://github.com/grpc/grpc/blob/master/doc/PROTOCOL-HTTP2.md),
  [auth support](https://github.com/grpc/grpc-go/blob/master/Documentation/grpc-auth-support.md),
  [keepalive](https://github.com/grpc/grpc-go/blob/master/Documentation/keepalive.md),
  [proxy](https://github.com/grpc/grpc-go/blob/master/Documentation/proxy.md),
  [versioning](https://github.com/grpc/grpc-go/blob/master/Documentation/versioning.md),
  [v1.86.0 release](https://github.com/grpc/grpc-go/releases/tag/v1.86.0)
- Go HTTP streaming:
  [`ResponseController` source](https://github.com/golang/go/blob/master/src/net/http/responsecontroller.go),
  [RFC 9113 HTTP/2](https://www.rfc-editor.org/rfc/rfc9113.html)
- WebSockets and SSE: [RFC 6455](https://www.rfc-editor.org/rfc/rfc6455.html),
  [RFC 8441](https://www.rfc-editor.org/rfc/rfc8441.html),
  [WHATWG WebSockets](https://websockets.spec.whatwg.org/),
  [WHATWG server-sent events](https://html.spec.whatwg.org/multipage/server-sent-events.html),
  [Envoy HTTP upgrades](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/http/upgrades)
- Schema/versioning: [Protobuf best practices](https://protobuf.dev/best-practices/dos-donts/),
  [proto3 guide](https://protobuf.dev/programming-guides/proto3/),
  [Buf breaking changes](https://buf.build/docs/breaking/),
  [Buf code generation](https://buf.build/docs/generate/)
- Alternatives: [NATS core concepts](https://docs.nats.io/nats-concepts/core-nats/queue),
  [NATS subjects](https://docs.nats.io/nats-concepts/subjects),
  [NATS JetStream](https://docs.nats.io/nats-concepts/jetstream),
  [NATS authentication](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/auth_intro),
  [nats.go](https://github.com/nats-io/nats.go),
  [Twirp wire protocol](https://twitchtv.github.io/twirp/docs/spec_v7.html),
  [Twirp README](https://github.com/twitchtv/twirp),
  [Cap'n Proto RPC](https://capnproto.org/rpc.html),
  [Cap'n Proto Go package](https://pkg.go.dev/capnproto.org/go/capnp/v3),
  [JSON-RPC 2.0](https://www.jsonrpc.org/specification), [Go net/rpc](https://pkg.go.dev/net/rpc)

[connect-protocol]: https://connectrpc.com/docs/protocol/
[connect-streaming]: https://connectrpc.com/docs/go/streaming/
[connect-deployment]: https://connectrpc.com/docs/go/deployment/
[connect-inprocess]: https://connectrpc.com/docs/go/in-process-transport/
[connect-interceptors]: https://connectrpc.com/docs/go/interceptors/
[connect-errors]: https://connectrpc.com/docs/go/errors/
[connect-grpc-compat]: https://connectrpc.com/docs/go/grpc-compatibility/
[connect-headers]: https://connectrpc.com/docs/go/headers-and-trailers/
[connect-serialization]: https://connectrpc.com/docs/go/serialization-and-compression/
[connect-readme]: https://github.com/connectrpc/connect-go
[connect-v2-guide]: https://github.com/connectrpc/connect-go/blob/main/docs/v2-guide.md
[connect-v2-migration]: https://github.com/connectrpc/connect-go/blob/main/docs/v2-migration.md
[connect-v2-2]: https://github.com/connectrpc/connect-go/releases/tag/v2.2.0
[connect-go-gomod]: https://github.com/connectrpc/connect-go/blob/main/go.mod
[grpc-core]: https://grpc.io/docs/what-is-grpc/core-concepts/
[grpc-deadlines]: https://grpc.io/docs/guides/deadlines/
[grpc-auth]: https://grpc.io/docs/guides/auth/
[grpc-status]: https://grpc.io/docs/guides/status-codes/
[grpc-keepalive]: https://grpc.io/docs/guides/keepalive/
[grpc-retry]: https://grpc.io/docs/guides/retry/
[grpc-health]: https://grpc.io/docs/guides/health-checking/
[grpc-reflection]: https://grpc.io/docs/guides/reflection/
[grpc-lb]: https://grpc.io/docs/guides/custom-load-balancing/
[grpc-go-quickstart]: https://grpc.io/docs/languages/go/quickstart/
[grpc-protocol]: https://github.com/grpc/grpc/blob/master/doc/PROTOCOL-HTTP2.md
[grpc-go-auth]: https://github.com/grpc/grpc-go/blob/master/Documentation/grpc-auth-support.md
[grpc-go-keepalive]: https://github.com/grpc/grpc-go/blob/master/Documentation/keepalive.md
[grpc-go-proxy]: https://github.com/grpc/grpc-go/blob/master/Documentation/proxy.md
[grpc-go-release]: https://github.com/grpc/grpc-go/releases/tag/v1.86.0
[grpc-bufconn]: https://pkg.go.dev/google.golang.org/grpc/test/bufconn
[go-responsecontroller]: https://github.com/golang/go/blob/master/src/net/http/responsecontroller.go
[rfc9113]: https://www.rfc-editor.org/rfc/rfc9113.html
[rfc6455]: https://www.rfc-editor.org/rfc/rfc6455.html
[rfc8441]: https://www.rfc-editor.org/rfc/rfc8441.html
[whatwg-sse]: https://html.spec.whatwg.org/multipage/server-sent-events.html
[envoy-upgrades]: https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/http/upgrades
[protobuf-best-practices]: https://protobuf.dev/best-practices/dos-donts/
[protobuf-proto3]: https://protobuf.dev/programming-guides/proto3/
[buf-breaking]: https://buf.build/docs/breaking/
[buf-generate]: https://buf.build/docs/generate/
[nats-core]: https://docs.nats.io/nats-concepts/core-nats/queue
[nats-jetstream]: https://docs.nats.io/nats-concepts/jetstream
[nats-auth]: https://docs.nats.io/running-a-nats-service/configuration/securing_nats/auth_intro
[nats-go]: https://github.com/nats-io/nats.go
[twirp-readme]: https://github.com/twitchtv/twirp
[twirp-spec]: https://twitchtv.github.io/twirp/docs/spec_v7.html
[capnp-rpc]: https://capnproto.org/rpc.html
[capnp-go]: https://pkg.go.dev/capnproto.org/go/capnp/v3
[jsonrpc]: https://www.jsonrpc.org/specification
[go-netrpc]: https://pkg.go.dev/net/rpc
