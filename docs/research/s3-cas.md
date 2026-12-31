# S3 for a content-addressed store with a per-worker local cache

Research for issue #6. Scope: Amazon S3 capabilities and constraints relevant to a content-addressed
action cache and CAS, with immutable artifacts addressed by digest and a local cache on each Linux
worker. "S3" below means Amazon S3 general-purpose buckets unless noted; S3-compatible differences
are called out separately.

## Bottom line for Monarch

- Use S3 as a store of **immutable, independently verifiable objects**, not as a transactional
  database. A single-key PUT is atomic and strongly consistent, but S3 has no multi-key transactions
  and default concurrent writers are last-writer-wins. Upload payloads first and publish a manifest
  or action-cache entry last; use conditional writes on single keys where first-writer-wins is
  required. See [Consistency and concurrency](#consistency-and-concurrency).
- **The CAS digest is a client-side contract, not an S3 feature.** S3 does not check that an
  object's bytes match its key. S3 checksums and ETags are useful integrity signals, but must not be
  used as the CAS identity. Compute and verify the CAS digest locally; an S3-side SHA-256 checksum
  on a multipart object is composite-only. See
  [Integrity, digests, and checksums](#integrity-digests-and-checksums).
- Prefer **direct worker-to-S3 data transfers** in the same Region, with a small control plane for
  metadata, credential vending, or presigned URLs. A validating proxy gives central control but puts
  all artifact bytes (and a new failure domain) on the proxy path. Direct S3 access cannot validate
  `digest == content`; that must be handled by trust, verification on read, or a separate
  verification/promotion step. See
  [Access paths and authorization](#access-paths-authorization-and-presigned-urls).
- Treat the local cache as a **verified, disposable read-through cache plus an upload queue**. It
  lets a worker keep building from cached digests while S3 is slow or unavailable, but a local
  upload is not globally visible until S3 acknowledges it and the manifest is published. Evict local
  blobs independently of shared-CAS GC. See
  [Local cache](#local-cache-read-through-write-through-and-eviction).
- Run shared-CAS GC separately from local eviction, with a grace window for uploads that have not
  yet been referenced by a committed manifest. S3 Lifecycle is day-granular, asynchronous, and
  dependency-unaware; use it for staging prefixes and incomplete multipart uploads, not as the sole
  reachability GC for the CAS. See [Garbage collection](#garbage-collection-in-the-shared-cas).
- **Do not assume S3 semantics from compatible providers.** Strong consistency, conditional writes,
  extra checksums, multipart limits, and lifecycle behavior vary across S3-compatible
  implementations; verify every feature Monarch depends on against the chosen provider version.

## Suggested object layout and access flow

This layout is a design proposal (synthesis), not an S3 requirement:

```text
cas/sha256/<aa>/<bb>/<digest>              # immutable blob, keyed by full digest
manifests/sha256/<aa>/<bb>/<digest>        # immutable description of a tree/artifact set
ac/<hash-of-action-key>                    # first-writer-wins action result record
staging/uploads/<writer-id>/<uuid>/...     # optional untrusted/staging uploads
```

Separating these classes into prefixes allows different IAM actions and Lifecycle rules. Encode the
digest algorithm in the key and use lowercase hex; include the digest's length or record it in
metadata if Monarch ever uses multiple digest algorithms. Prefer one small metadata object per
logical snapshot, written after all blobs it references, rather than a mutable object that is edited
by multiple writers.

A typical read is: check local disk by digest; on a hit, serve the verified file; on a miss, fetch
the object (or ranges), verify the digest and size, atomically admit it locally, then serve it. A
typical write is: stream and hash into a local temp file; verify the digest; upload the blob to S3;
wait for S3 acknowledgement; upload/publish the manifest or action record last. A worker may use its
local copy before the S3 upload finishes only if no other worker or the scheduler is told that the
artifact is globally available.

## Object keys and layout

### What S3 guarantees

- The S3 data model is flat: buckets contain objects, not real subdirectories. Slash-delimited
  prefixes and delimiters only describe a logical hierarchy, and the console creates zero-byte
  folder objects. A key is a UTF-8 sequence, case-sensitive, with a maximum of 1,024 bytes including
  any prefixes and delimiters.[^s3-keys]
- Keys can contain almost anything, but AWS recommends DNS-safe characters. Keys containing `./` or
  `../` path segments can be interpreted as relative paths by some tools, and `%`, `?`, `#`,
  backslashes, braces, and other punctuation require care across applications. AWS recommends
  avoiding period-only segments.[^s3-keys]
- `ListObjectsV2` on a general-purpose bucket returns keys in lexicographical order and returns at
  most 1,000 keys per response by default (possibly fewer, never more). It is paginated with a
  continuation token. Directory buckets (S3 Express One Zone) do **not** return keys in
  lexicographical order.[^s3-list][^s3-express]

### Request-rate and prefix behavior

S3 supports at least 3,500 PUT/COPY/POST/DELETE or 11,000 GET/HEAD requests per second per
"partitioned prefix", and automatically scales higher over time. Scaling is gradual and can produce
`503 Slow Down` errors while a new or busier prefix scales. AWS says a prefix is any leading set of
characters; `/` is not special, and folder-like paths alone do not increase request rate. It
recommends spreading traffic across prefixes, for example by prepending a character derived from a
hash of the key name.[^s3-performance]

Content hashes already distribute their leading hex digits, so a shard derived from the digest (e.g.
the first one or two hex characters after the class prefix) gives deterministic spread at no
semantic cost. Benchmark before adding more sharding: under the documented per-prefix rates, a small
CAS is unlikely to need complex partitioning, while a large multi-thousand-worker fleet may benefit
from hash sharding.

### Layout consequences for a CAS

- Use safe, canonical key segments such as `sha256/<hex>`; avoid user-controlled names, `..`,
  spaces, `?`, `#`, and percent signs in keys. This avoids URL-encoding and tool differences and
  keeps keys short.[^s3-keys]
- Do not depend on directory renames, directory listings as transactions, or atomic moves of a tree.
  S3 has no real directories and no multi-key atomic update.[^s3-consistency][^s3-keys]
- `ListObjectsV2` returns sorted keys, which is useful for deterministic enumeration, but it is
  still a paginated, billed API, not a snapshot of a concurrent bucket. Directory buckets break the
  sorted-order assumption.[^s3-list][^s3-express]
- A digest-sharded path is valid, but a Lifecycle rule can filter by key prefix; if per-class
  Lifecycle rules matter, keep the class prefix first (`cas/...`) or use separate buckets. AWS
  Lifecycle filters support shared key prefixes and tags.[^s3-lifecycle-rules]

## Consistency and concurrency

### Strong consistency facts

AWS documents **strong read-after-write consistency** for PUT and DELETE requests in all Regions,
including writes to new objects, PUT requests that overwrite existing objects, and DELETE requests.
Read operations on object metadata such as HEAD are strongly consistent as well. After a successful
PUT response, a subsequent GET or LIST returns the new data.[^s3-consistency]

Updates to a single key are **atomic**: a concurrent GET of an overwritten key returns either the
old object or the new object, never partial or corrupt data. S3 says it "never adds partial
objects"; a successful `PutObject` means the whole object was added.[^s3-consistency][^s3-putobject]

Important limits:

- **No multi-key atomicity.** S3 cannot make the update of one key depend on another; that must be
  designed into the application.[^s3-consistency]
- **No default lock for concurrent writers.** Two concurrent PUTs to the same key use
  last-writer-wins semantics; the order in which writers receive acknowledgements is not
  predictable. S3 tells applications to build locking where needed.[^s3-consistency]
- **Bucket configuration is eventually consistent.** In particular, after first enabling S3
  Versioning, AWS recommends waiting 15 minutes before writing to the bucket. This is separate from
  object strong consistency.[^s3-consistency]
- Strong consistency is per operation on S3. It does not turn multiple ranged GETs, multiple key
  reads, or a paginated LIST sequence into a transaction or snapshot.

### Conditional writes and deletes

S3 supports optimistic concurrency on single keys:

- `PutObject`, `CompleteMultipartUpload`, and `CopyObject` support `If-None-Match: *` to create only
  if the key does not currently exist, and `If-Match: <ETag>` to write only if the current object's
  ETag matches. Conditional writes require AWS Signature Version 4. `If-None-Match` requires
  `s3:PutObject`; `If-Match` requires both `s3:PutObject` and
  `s3:GetObject`.[^s3-conditional-writes]
- With `If-None-Match: *`, the first write to finish succeeds; later concurrent writes receive
  `412 Precondition Failed`. A concurrent delete can produce `409 Conflict`; a concurrent delete
  with `If-Match` can produce `404 Not Found`. For `CompleteMultipartUpload`, a `409` requires
  abandoning that multipart upload, creating a new one, and re-uploading
  parts.[^s3-conditional-writes]
- In-progress multipart uploads are not considered by conditional checks. Another writer can create
  the key while an MPU is in flight, causing the MPU's conditional completion to fail with
  `412`.[^s3-conditional-writes]
- Conditional deletes apply only to the current version. `DeleteObject` and `DeleteObjects` accept
  `If-Match: <ETag>` to delete only an unchanged object, or `If-Match: *` to delete only if the key
  currently exists; mismatches return `412`, and concurrent changes can return `409` or
  `404`.[^s3-conditional-deletes]
- General-purpose bucket policies can require conditional headers via `s3:if-none-match` and
  `s3:if-match`, but multipart initiation/part uploads must be exempted with
  `s3:ObjectCreationOperation` because those APIs do not accept the headers. Under such a policy,
  `CopyObject` without a conditional header is denied, and `CopyObject` with one returns
  `501 Not Implemented` according to the enforcement documentation.[^s3-enforce-conditional]

S3 Object Lock is **not** a concurrent-writer lock or a CAS primitive. It is a WORM/retention
feature that works only in versioning-enabled buckets and protects specific object versions; it does
not prevent new versions or delete markers from being created. Compliance mode cannot be shortened
or bypassed even by the root user; governance mode can be bypassed with special
permission.[^s3-object-lock]

### Implications for Monarch

- Make immutable blobs genuinely immutable by construction: key = digest, use `If-None-Match: *` on
  creates, and treat `412` as "another writer got there first" after checking the existing object's
  size/checksum/digest policy. Consider a bucket policy that enforces conditional creation for CAS
  prefixes, subject to the MPU and `CopyObject` caveats.[^s3-enforce-conditional]
- If an action-cache record is a single key, use `If-None-Match: *` for first-writer-wins. If
  records must be mutable, use a read-modify-write loop with `If-Match: <ETag>` and retry
  `412`/`409` after re-reading. Do not hold any lock across keys or expect a lease to cover several
  objects.[^s3-conditional-writes][^s3-consistency]
- An ETag is an opaque version token, not the CAS digest. ETags are not an MD5 of the data for
  multipart objects or for objects encrypted with SSE-KMS/SSE-C, and may change when an object is
  copied.[^s3-integrity]
- Publish data before manifests and make each manifest a single object. A failed upload leaves
  unreferenced bytes (cleanup via grace-period GC), not a partially visible
  object.[^s3-consistency][^s3-mpu]

## Integrity, digests, and checksums

### S3 checksum capabilities

S3 supports additional checksums including CRC64NVME, CRC32, CRC32C, SHA-1, SHA-256, MD5, and other
hash algorithms. For uploads, the client can provide a checksum; S3 independently computes the
object checksum and rejects the request with `BadDigest` if values differ. S3 stores the checksum as
object metadata, and clients can request it with `x-amz-checksum-mode: ENABLED` on
GET/HEAD.[^s3-integrity][^s3-getobject]

There are two checksum types for multipart objects:

- **Full-object** checksums cover all bytes. In multipart uploads they are available for CRC64NVME,
  CRC32, and CRC32C, not for SHA-1 or SHA-256.[^s3-integrity]
- **Composite** checksums are calculated from per-part checksums. SHA-1 and SHA-256 support only
  composite checksums in multipart uploads.[^s3-integrity]
- `PutObject` produces full-object checksums. If no checksum algorithm is specified and the SDK does
  not calculate one, S3 now automatically uses CRC64NVME.[^s3-integrity]

ETag caveats are significant: an ETag is an MD5 digest of object data only for certain single-part
uploads (not multipart, not SSE-C/SSE-KMS); multipart ETags are derived from part MD5s plus a part
count; a copy can change the stored checksum even if object bytes are unchanged; metadata-only
changes do not change ETag.[^s3-integrity]

### What this means for a content-addressed store

S3 checksums protect against corruption in transit/storage and let S3 reject a bad upload. They do
**not** establish that the bytes match the object key. For a CAS:

1. Compute the CAS digest locally while writing the object; derive the key from it; verify size.
2. Send a supported S3 checksum with the upload so S3 can validate transport integrity too. If the
   CAS digest is SHA-256 and the object uses multipart upload, S3 can validate only a composite
   SHA-256 checksum; it cannot validate the full-object SHA-256. Compute and store the full CAS
   digest separately, or use CRC64NVME/CRC32C as the S3 transport checksum in addition to SHA-256 as
   the CAS identity.
3. On download, verify the CAS digest over the exact bytes before admitting them to the local cache
   or serving them to an action. Do not trust the object key, ETag, or S3 checksum header as proof
   that the CAS digest matched. This follows the same principle as the Remote Execution API, which
   requires servers not to trust client-provided digests and clients to verify downloaded
   data.[^remote-exec-api]

For a ranged GET, the returned bytes are only part of the object. S3 can expose checksums for
individual parts of a completed multipart object via `partNumber` or a range aligned to a part, but
a partial range cannot by itself prove the full object's digest.[^s3-integrity] If Monarch splits
objects into independently addressed chunks, store a digest per chunk and verify each chunk;
otherwise verify the full object after all ranges are assembled.

## Multipart uploads

### Limits and lifecycle

- A single `PUT` can upload at most 5 GB. Multipart upload is recommended from about 100 MB and
  supports objects up to 48.8 TiB (the documented current maximum, based on 10,000 parts × 5
  GiB).[^s3-upload-objects][^s3-mpu-limits]
- A multipart upload has at most 10,000 parts, numbered 1–10,000. Each part except the last must be
  5 MiB–5 GiB; the last part has no minimum. Checksummed multipart uploads require consecutive part
  numbers beginning at 1.[^s3-mpu-limits][^s3-integrity]
- Parts upload independently and can be retried individually. The object is not available as a
  complete object until `CompleteMultipartUpload`; S3 then constructs the object from the listed
  parts. In-progress parts are not visible as the final object.[^s3-mpu][^s3-putobject]
- In-progress multipart uploads have no expiry; the writer must complete or abort them. Parts are
  billed until completion or abort. AWS recommends an `AbortIncompleteMultipartUpload` Lifecycle
  rule to clean up abandoned uploads.[^s3-mpu][^s3-mpu-limits]
- The ETag of a multipart object is not an MD5 of the object data. With checksums, part numbers must
  be consecutive; nonconsecutive part numbers on completion produce an HTTP 500
  error.[^s3-mpu][^s3-integrity]

### Conditional and concurrent completion

Conditional create checks happen at `CompleteMultipartUpload`, not at `CreateMultipartUpload` or
`UploadPart`. Two writers can upload the same digest in parallel; only the first conditional
completion wins, and the other gets `412` (or `409`/`404` around a concurrent delete). A `409`
requires restarting the multipart upload.[^s3-conditional-writes]

Versioning changes the concurrency picture: in a versioning-enabled bucket, completing an upload
always creates a new version, and S3 documents that the current version can be determined by which
multipart upload was **initiated** most recently, even if another upload completes later. It also
documents that a complete response can report success without the object being visible if another
operation superseded or deleted it. For a mutable metadata key, a small single-request `PutObject`
is easier to reason about than a multipart upload.[^s3-mpu]

**CAS layout implication:** use multipart upload as a transport mechanism for large blobs. Its parts
are not independent CAS objects; the completed object is one key with one ETag. If Monarch wants
independently cacheable, evictable, or resumable chunks, define chunk boundaries in the CAS format
(and a chunk manifest) rather than relying on S3's internal multipart parts. If using range reads
against a multipart object, align ranges with the uploaded part boundaries where possible; AWS
recommends fetching at least part-aligned ranges for performance.[^s3-perf-guidelines]

## Ranged reads

S3 `GetObject` supports a single HTTP `Range` per request, following RFC 9110, and returns
`206 Partial Content` with `Content-Range` for a valid range. S3 does **not** support multiple
ranges in one GET request. `partNumber=1..10000` is effectively a ranged GET for a specific part of
a completed object.[^s3-getobject][^s3-download-objects]

Range reads can use concurrent connections to fetch different byte ranges of one object, which
improves aggregate throughput and retry granularity. AWS recommends concurrent range GETs for large
objects and aligning ranges to multipart part boundaries. A single GET is limited to 5 TB; larger
objects require ranges or `partNumber` requests.[^s3-perf-guidelines][^s3-download-objects]

Concurrency caveat: multiple range requests are separate GETs. If the key is mutable and overwritten
between requests, the ranges can come from different versions. Use immutable digest-shaped keys, or
pin a specific version/ETag with `versionId` or conditional `If-Match` on each request. Conditional
reads (`If-Match`, etc.) are supported on GET and HEAD; a presigned URL that signs `Range` also
needs `If-Range` included in signed headers if that header is
sent.[^s3-conditional-reads][^s3-presigned]

For a local cache, ranges are useful for lazily fetching parts of a large blob, but a partially
downloaded blob must not be served as complete. If the cache stores partial objects, track which
ranges are present, verify each range against the appropriate chunk digest (or verify the whole
object on completion), and only expose a complete digest-addressed file after verification.

## Atomic metadata and manifest publication

AWS's own consistency model gives the building blocks but not transactions:

- A single-key update is atomic and strongly consistent, so a reader sees either the old or the new
  complete object.[^s3-consistency]
- Updates are key-based; S3 has no way to make one key's update depend on another key's update
  without application logic.[^s3-consistency]
- `PutObject` never adds partial objects; a successful response means the whole object was stored.
  Multipart completion constructs the object only after all parts are
  supplied.[^s3-putobject][^s3-mpu]

A safe manifest protocol is therefore:

1. Upload and verify every referenced blob (data first).
2. Build the manifest in memory or a local temp file; compute its own digest; upload it as one small
   `PutObject` (not a multipart upload), including its own checksum. The manifest names blobs by
   digest and size, not by mutable paths.
3. Publish a single root/action-cache record last, using `If-None-Match: *` for create-once entries
   or `If-Match: <ETag>` for a mutable head. On `412`/`409`, re-read and resolve.
4. Readers treat a manifest as usable only after verifying its digest and ensuring referenced blobs
   are present (locally or fetchable). A missing referenced blob due to GC is an integrity or
   retention failure, not a cache hit.

Because there is no multi-key transaction, a crash between steps leaves unreferenced uploads; GC
must tolerate that. Conversely, a GC that deletes a blob between step 1 and step 3 can invalidate
the soon-to-be-published manifest; use a grace period or pinning protocol. Conditional writes
prevent overwriting a key but do not make the multi-object sequence atomic.

S3 Versioning can preserve old versions and delete markers, but it is not a substitute for a
manifest commit: it adds storage cost for every version, and in a versioning-enabled bucket deletes
add delete markers rather than removing versions unless Lifecycle noncurrent expiration is
configured.[^s3-versioning] Object Lock protects only retained versions and requires versioning; it
does not prevent new versions or delete markers.[^s3-object-lock]

## Access paths, authorization, and presigned URLs

### Direct worker access with IAM

AWS recommends IAM roles rather than embedding long-lived access keys, so applications receive
temporary, automatically rotated credentials. Least-privilege policies should grant only the
required S3 actions on required resources.[^s3-security] For a CAS, a typical split is:

- Workers: `GetObject`, `HeadObject`, `PutObject` (and `AbortMultipartUpload`/multipart actions as
  needed) on the CAS/manifest/action prefixes; no delete permissions.
- Garbage collector/administrator: separate role with delete/lifecycle permissions.
- Optional untrusted staging prefix: workers may put to their own staging prefix; a trusted promoter
  verifies and moves/publishes into the CAS prefix.

This split is a design suggestion. S3 authorization is action- and resource-based; S3 does not
verify that a key named for digest `D` contains bytes hashing to `D`.[^s3-security] A compromised or
buggy direct writer with `PutObject` on CAS keys can therefore poison the CAS. Mitigations are to
verify on read/admission, use a trusted verifier that reads the bytes before publication, or
restrict direct writes to a staging area and promote after verification. A trusted verifier that
reads every object adds a full read of traffic/cost; verify-on-read shifts the cost to consumers and
detects corruption but does not prevent a bad object from causing misses.

### Presigned URLs

A presigned URL grants time-limited, bearer-token access using the permissions of the AWS principal
that generated it. It can be used multiple times until expiry. The maximum lifetime is 7 days with
SigV4 for IAM-user credentials (console-created URLs are 1 minute–12 hours), but URLs created with
temporary credentials expire when those credentials do, often much sooner (e.g. role sessions or EC2
instance-profile credentials). S3 checks expiry at request time: an in-progress download can finish
after expiry, but a reconnect/restart after expiry fails.[^s3-presigned]

Key properties and cautions:

- Presigned URLs are bearer tokens; anyone who has the URL can use it within its permissions and
  lifetime, so avoid logging or sharing them. They are limited by the signer's permissions, and the
  HTTP method, path/key, headers, and query string must match what was signed. Clock drift, proxy
  header rewriting, or mismatched parameters cause signature errors.[^s3-presigned][^s3-sigv4-query]
- A presigned upload to a key replaces an existing object if one exists. Presigned URLs are not a
  create-if-absent primitive by themselves. The docs do not clearly document `If-None-Match`
  conditional headers on presigned uploads; do not assume they work without testing the target S3
  endpoint. For CAS, presign a unique staging key, or use direct SigV4 credentials for conditional
  final writes.[^s3-presigned][^s3-conditional-writes]
- SigV4 presigned URLs use `UNSIGNED-PAYLOAD`; headers to be sent must be in the signed header list,
  and signed query parameters must not conflict with signed headers.[^s3-sigv4-query] If `Range` is
  signed and `If-Range` is present, S3 requires `If-Range` to be signed too.[^s3-presigned]
- SigV4 presigned uploads support additional checksums (including SHA-256 and CRC algorithms) when
  the appropriate checksum header is included in the upload request; signing details for checksum
  headers should be verified against the target endpoint.[^s3-presigned]

### Proxy versus direct data plane

A proxy in front of S3 centralizes authentication, request policy, audit logging, digest validation,
and credential hiding: workers need only talk to the proxy. But every artifact byte then traverses
the proxy, adding a network hop, proxy bandwidth/CPU cost, and a new availability bottleneck. It can
also invalidate SigV4 signatures if it modifies signed headers; the same clock/header constraints
apply to any intermediary.[^s3-sigv4-header]

A common split is a **control plane** (scheduler/API) that issues short-lived credentials or
presigned URLs and records metadata, with a **data plane** from workers directly to S3. This keeps
large transfers off the scheduler and scales with S3 connections. Presigned URLs are a good fit for
read-only downloads or single-use staging uploads when the control plane already authorizes the
operation; direct scoped credentials are a better fit for high-rate, multi-object, conditional CAS
writes. A validating proxy or post-upload verifier is justified when workers are untrusted and
Monarch must prevent poisoned CAS keys; accept the extra read or proxy hop as the cost of that
guarantee.

## Latency, throughput, and egress behavior

- AWS's performance guidance gives roughly **100–200 ms** small-object and first-byte latency for
  latency-sensitive S3 workloads. Treat this as typical guidance, not an SLA. A local cache is the
  main way to keep small-artifact build steps fast; without it, every small artifact incurs a
  network round trip.[^s3-performance]
- Request rates scale per partitioned prefix (at least 3,500 writes or 11,000 reads/HEADs per second
  per prefix, with automatic scaling). During scaling, `503 Slow Down` responses are possible; SDKs
  retry them, and AWS advises timeouts and retries for latency-sensitive
  requests.[^s3-performance][^s3-perf-guidelines]
- For large objects, parallel connections and byte-range GETs improve aggregate throughput and
  reduce retry cost. S3 Transfer Acceleration uses edge locations for long-distance internet
  transfers and is priced separately; it is not usually needed for workers in the same Region as the
  bucket.[^s3-perf-guidelines][^s3-pricing]
- Requests are billed by type: PUT/COPY/POST/LIST per 1,000 and GET-type requests per 1,000; DELETE
  is free. A remote HEAD/existence check is still a billed request, so local hits should avoid a
  remote existence check for immutable digest keys.[^s3-pricing]
- Data transfer pricing: inbound data from the internet is free; transfers from S3 to an AWS service
  in the same Region are free; internet outbound is charged after a 100 GB/month aggregate free tier
  (current at time of writing); cross-Region and accelerated transfers have their own
  charges.[^s3-pricing]
- Network path matters even for same-Region workers: a NAT gateway adds hourly and per-GB data
  processing charges, whereas an S3 gateway VPC endpoint has no additional charge and lets VPC
  traffic reach S3 without an internet or NAT path. Gateway endpoints are Region-scoped and do not
  extend to on-premises, peered cross-Region VPCs, or transit gateways; use interface endpoints
  (additional cost) for those cases.[^s3-vpc-endpoint][^s3-vpc-pricing]

Co-locate the bucket and workers in one Region, route through a gateway VPC endpoint where possible,
and keep large data on direct worker-to-S3 paths. Use local caching to remove repeated
request/latency costs, and use ranges/parallel streams for large artifacts.

S3 Express One Zone directory buckets are a low-latency alternative but are not a drop-in
replacement: among other differences, their `ListObjectsV2` is unordered, ETags are random, and
features including S3 Versioning, Object Lock, S3 Event Notifications, and Lifecycle transitions are
not supported. Directory buckets are located in a specific Availability Zone or Local Zone, so
availability and cost tradeoffs differ from general-purpose multi-AZ buckets.[^s3-express]

## Offline and degraded operation

S3 is designed for high durability and availability: general-purpose storage is designed for
99.999999999% durability and 99.99% availability of objects over a given year, stores data across at
least three Availability Zones in a Region, and has an SLA with service credits below 99.9% monthly
uptime. It is still a remote service, not a local filesystem: outages, throttling, network
partitions, and credential expiry happen.[^s3-durability][^s3-sla]

Under degradation:

- **Local cache hits still work** because they are local files. A miss that requires a GET or a
  missing manifest cannot be served from S3 while S3 is unreachable. Builds should fail or wait on
  required misses rather than silently substituting wrong content.
- **Local writes must be distinguished from shared writes.** A worker can compile and use its own
  content locally, but other workers and the scheduler cannot see it until upload succeeds and a
  manifest is published. Keep local-only artifacts in a distinct state; do not advertise a digest in
  shared metadata before S3 acknowledges it.
- **Queue uploads idempotently.** Content-addressed keys and conditional `If-None-Match: *` make
  retries safe: retry on `409`/5xx, treat `412` as "already exists" after verification. Multipart
  uploads can resume by retrying failed parts while the upload ID remains valid; on `409` during
  completion, restart the multipart upload.[^s3-conditional-writes][^s3-mpu]
- **Retry with backoff and bounded queues.** S3 throws `503 Slow Down` while scaling and SDKs retry
  it; a durable local upload spool needs a size cap so an offline or failing S3 cannot fill the
  worker disk. Do not mark queued content as globally available.
- **Do not run shared GC while the system cannot observe current roots.** An offline worker may
  still be using a manifest that is not visible to a GC run elsewhere; there is no multi-key lease
  that automatically protects it. Grace periods, explicit external pins, or conservative retention
  are required.

The local cache is therefore an availability optimization and an offline read buffer, not a
distributed consensus or write-back replication system.

## Local cache: read-through, write-through, and eviction

### Roles and admission

A read-through cache fetches from the backing store on a miss and fills the cache; a write-through
path updates the backing store and cache as part of the same logical write, while a
write-back/outbox path makes local content visible before the backing store is
updated.[^cache-aside] For Monarch, use read-through for artifact fetches and a verified
write-through or explicitly queued write-back pipeline for uploads, with global publication gated on
S3 acknowledgement.

Local admission must verify content before it becomes visible:

- Stage to a uniquely named temp file in the **same filesystem/directory** as the final blob, stream
  while computing the CAS digest and length, compare to the expected digest and size, then
  atomically `rename` to the digest path. Linux `rename(2)` atomically replaces the target and
  readers see either old or new, never a missing/partial path; it fails across filesystems with
  `EXDEV`.[^linux-rename] Go's `os.Rename` has these Unix semantics; on non-Unix platforms it is not
  atomic.[^go-rename]
- For a disposable cache, atomic rename after verification may be enough; if local state must
  survive crashes, `fsync` the temp file before rename and `fsync` the containing directory after
  rename. `fsync` on a file does not ensure the directory entry reached disk; `close` does not
  guarantee durability. Bazel's disk cache explicitly fsyncs temp files before rename for this
  reason.[^linux-fsync][^linux-close][^bazel-diskcache]
- Never publish first and verify later. The Remote Execution API requires CAS servers to verify
  digests before admitting blobs and clients to verify downloaded data against digest and size; the
  same rule applies to a local cache backed by S3.[^remote-exec-api]
- Content-addressed blobs should be immutable and read-only. On corruption or digest mismatch,
  quarantine/delete the bad local file and refetch; treat missing blobs as cache misses.

### Eviction and concurrency

- Use a bounded **size and/or age** policy. Bazel's disk cache uses LRU based on mtime, supports
  maximum size and age, deletes oldest-first, rechecks mtime before deletion, and takes an exclusive
  GC lock; an in-flight build that loses a race treats eviction as a miss and
  retries.[^bazel-gc][^bazel-caching]
- Do not use filesystem `atime` for LRU: Linux commonly mounts with `relatime`, so atime updates are
  limited, and atime may be unavailable or externally modified. Update mtime explicitly on cache hit
  and admission, as Bazel does.[^linux-mount][^bazel-diskcache]
- Evicting action/index entries before their referenced blobs avoids dangling local references.
  Bazel updates an action result's mtime before its referenced CAS blobs so oldest-first LRU deletes
  the index entry first; alternatively, treat any missing referenced blob as a cache miss and
  refetch.[^bazel-diskcache]
- Linux readers should open a file once and read through the descriptor. `unlink(2)` removes the
  name immediately, but if a process has the file open the inode and its disk space persist until
  the last descriptor closes; an evictor can unlink while readers continue safely. Expect temporary
  disk usage above the configured logical cap while old readers drain.[^linux-unlink]
- Hard links can deduplicate immutable files within one filesystem and survive name removal until
  all links are gone, but `link(2)` will not overwrite an existing path or cross mounts; only
  hard-link immutable content and account for links in GC.[^linux-link][^linux-rename]
- Serialize concurrent downloads for the same digest (single-flight) and rely on atomic rename for
  racing writers; verify the winner or treat existing verified blob as success. A local GC should
  not delete a blob that a concurrent writer just committed but has not yet indexed.

Because local eviction can drop any cached digest and re-fetch it from S3 (when online), local LRU
does not need to follow global reachability. The exception is degraded/offline operation: evicting
the only local copy of a needed artifact may make it unavailable until S3 returns. Keep in-use pins
for running actions and reserve headroom rather than evicting aggressively while offline.

## Garbage collection in the shared CAS

There are two distinct GC problems: **local cache eviction** (bounded by local disk, described
above) and **shared CAS deletion** (safe only after no future manifest/snapshot can reference an
object).

### S3-native tools and their limits

- **Lifecycle expiration** can delete objects by prefix/tag/size filters after a number of days.
  Expiration is queued asynchronously; AWS says objects may not actually be deleted until days or
  even weeks after the rule is satisfied and does not guarantee a completion time. It recommends not
  relying on Lifecycle alone for fixed deletion deadlines. Action dates are rounded to midnight UTC,
  and bucket policies cannot prevent Lifecycle
  deletions.[^s3-lifecycle-delay][^s3-lifecycle-rules][^s3-lifecycle-expire]
- **AbortIncompleteMultipartUpload** is a Lifecycle action to stop abandoned multipart uploads after
  a number of days; it cannot be combined with tag-based filters. Incomplete multipart parts are
  billed until complete or abort.[^s3-lifecycle-rules][^s3-mpu]
- **Versioning** changes deletion semantics: deleting a current version adds a delete marker; old
  versions remain and are billed unless noncurrent-version expiration is configured. A Lifecycle
  expiration on a versioned bucket adds a delete marker (or removes an expired marker), not
  necessarily physical deletion.[^s3-versioning][^s3-lifecycle-expire]
- **Object Lock** can prevent permanent deletion/overwrite of a protected version until retention
  expires (or compliance mode ends); it is a retention control, not a GC mechanism.[^s3-object-lock]
- **S3 Inventory** gives scheduled CSV/ORC/Parquet listings (daily or weekly, with all versions
  optionally) without using List APIs; the first report can take up to 48 hours, and reports are not
  guaranteed sorted. It is useful for auditing large buckets but too delayed for precise online
  reachability GC.[^s3-inventory]
- **ListObjectsV2** is strongly consistent per request and returns up to 1,000 keys per page;
  `DeleteObjects` accepts up to 1,000 keys per request and reports per-key success/failure. Listing
  and GET/PUT requests are billed; DELETE requests are
  free.[^s3-list][^s3-delete-objects][^s3-pricing]

Lifecycle is a good fit for **staging prefixes**, temporary uploads, and abandoned multipart
uploads. It is a poor fit for deleting "unreferenced" CAS blobs because it has no knowledge of
reachability and its asynchronous delays are unpredictable.

### A reachability GC pattern

Because S3 has no multi-key transactions, avoid distributed reference counts in object metadata. Use
mark-and-sweep with immutable roots and a safety window:

1. **Mark:** enumerate live roots (current manifests/action-cache entries/workspace snapshots) and
   traverse referenced digests, similarly to Nix's reachability GC from roots or the conceptual mark
   phase of a tracing collector.[^nix-gc] Read manifests and their references; verify manifests
   while traversing.
2. **Sweep:** list CAS keys and delete those not marked, preferably in batches via `DeleteObjects`;
   handle per-key failures and retry. Protect staging/in-flight uploads by never marking a blob
   older than a grace window as garbage, or by integrating an external pin/lease store.
3. **Grace and race handling:** a blob uploaded just before a manifest commit may not be reachable
   from any root observed by the mark phase. A grace period longer than the maximum
   upload-to-manifest-commit window prevents this race. Conversely, GC cannot atomically freeze new
   references; pin new builds externally or allow a conservative grace. Since LIST is not a
   transaction snapshot, do not assume concurrent writes are excluded.
4. **Quarantine if needed:** support a tag/prefix for "marked for deletion later" or a two-pass
   delay; avoid quickly deleting content that a late reader may still need. Object Lock can prevent
   the delete if retention is required, but it also prevents intentional GC until expiry.
5. **Local caches are outside shared GC:** evict locally by size/age; a local copy of a globally
   deleted blob is still valid content (if it verifies), while a local miss after global deletion
   cannot be repaired.

If Monarch's scheduler or metadata store can hold the authoritative root set and in-flight leases,
use that to avoid the "GC sees no root yet" race; S3 alone cannot provide a cross-object transaction
between uploading a blob, committing a root, and deleting old roots.[^s3-consistency]

## S3-compatible implementations and uncertainties

Amazon S3 documentation is authoritative only for Amazon S3. S3-compatible services implement
subsets with different defaults and gaps. Before selecting a provider or designing a fallback,
verify at least: strong consistency and list semantics; `If-None-Match`/`If-Match` on `PutObject`
and `CompleteMultipartUpload` and conditional deletes; SigV4 query signing; checksum algorithms
including multipart composite/full-object behavior; multipart minimum part size and part count;
range GET behavior; Lifecycle support and timing; and inventory/list consistency.

The following is a non-exhaustive snapshot from vendor documentation/source as of the access date.
Compatibility matrices can lag releases, and managed providers may have per-bucket configuration
limits not listed here.

### Cloudflare R2

R2 is the closest to AWS on conditional writes but differs on checksums and multipart shape:

- R2 documents globally strongly consistent read-after-write, metadata update, delete, and list
  operations, with last-writer-wins for concurrent writes. Caching on custom domains relaxes
  consistency, and a `404 NoSuchKey` does not prove an earlier in-flight write
  failed.[^r2-consistency]
- `If-Match`, `If-None-Match`, `If-Modified-Since`, and `If-Unmodified-Since` are supported on
  PutObject, CreateMultipartUpload, and CompleteMultipartUpload, evaluated atomically at commit;
  competing conditional writes are serialized. `If-None-Match: *` gives create-once semantics. A
  condition on CreateMultipartUpload is only an early check and is not retained: the condition must
  be placed on CompleteMultipartUpload. A failed condition there aborts the upload and discards its
  parts. DeleteObject has no conditional headers listed in the API matrix.[^r2-conditions][^r2-api]
- Checksum support is **composite-only** for SHA-1, SHA-256, CRC32, and CRC32C, and
  **full-object-only** for CRC64NVME. This differs from Amazon S3, where CRC32 and CRC32C can be
  full-object checksums. A Monarch design that relies on a full-object SHA-256 checksum at S3 will
  not get one from R2.[^r2-api]
- Multipart parts are 5 MiB–5 GiB (last part smaller allowed), max 10,000 parts, but all non-last
  parts must be the **same size**, and the maximum multipart object is about 4.995 TiB. This is a
  hard constraint on variable-size chunkers.[^r2-uploads][^r2-limits]
- Ranged GET and `partNumber` are supported; presigned GET/HEAD/PUT/DELETE support 1 second–7 days
  expiry and are reusable until expiry. Browser POST form uploads are
  unsupported.[^r2-api][^r2-presigned]
- Object Lifecycle supports prefix rules (up to 1,000), deletion is typically within 24 hours of
  `x-amz-expiration` but may take longer, and incomplete multipart uploads expire after 7 days by
  default.[^r2-lifecycle]
- Same-key writes are capped at **1 per second** and excess rates return 429; bucket management is
  50 requests/second. R2's limits page does not document an S3 per-prefix request-rate limit and
  suggests bucket sharding for high concurrency.[^r2-limits][^r2-troubleshooting]

### MinIO (AIStor)

- MinIO documents strict read-after-write and list-after-write consistency, with atomic and strictly
  consistent operations, when backed by local filesystems; NFS breaks the consistency
  guarantee.[^minio-deploy][^minio-expansion]
- Its compatibility matrix lists `If-Match` on Get/Head/Put/Copy/Delete/CreateMultipartUpload and
  `If-None-Match` on Get/Head/Put/Copy/CreateMultipartUpload; `DeleteObjects` supports per-object
  `<ETag>` conditions. The matrix does not list `If-None-Match` on DeleteObject or conditional
  CompleteMultipartUpload, although current upstream MinIO source checks `If-Match`/`If-None-Match`
  there and in PutObject under a namespace lock. Treat exact conditional behavior as
  **version-dependent** and test the deployed release.[^minio-compat][^minio-mpu-source]
- MinIO accepts CRC32, CRC32C, CRC64NVME, SHA1, SHA256 (plus non-AWS extensions) and reports
  `FULL_OBJECT` or `COMPOSITE`, but its public compatibility docs do not provide a per-algorithm
  full/composite matrix like AWS's. This is an **open uncertainty** for SHA-256 multipart
  verification.[^minio-compat]
- Multipart limits differ from AWS: max 10,000 parts, part size 5 MiB–5 TiB (last part 0 B–5 TiB),
  and a maximum object size around 48 PiB. A portability layer must not assume AWS's 5 GiB part or
  48.8 TiB object limits.[^minio-thresholds]
- Ranged GET and presigned URLs (normally 1 second–7 days, default 7 days) are
  supported.[^minio-go-sdk]
- Lifecycle expiration/noncurrent rules are processed by a low-priority scanner, so reclamation is
  not immediate. Incomplete multipart uploads are auto-removed after a default 24 hours
  (`stale_uploads_expiry`, swept every 6 hours), while the AWS-compatible
  `AbortIncompleteMultipartUpload` Lifecycle action is documented as unsupported through
  `PutBucketLifecycle`.[^minio-lifecycle][^minio-compat]
- MinIO documents no hard prefix limit, suggests targeting roughly 10,000 objects per prefix on
  modest hardware, and exposes configurable per-bucket/per-prefix/per-API request-rate and
  concurrency QoS rather than fixed defaults.[^minio-objects][^minio-qos]

### Backblaze B2

B2's S3-compatible API does not document the primitives Monarch would rely on for a safe CAS:

- Backblaze describes strong consistency (a confirmed write is visible without delay), but its
  current S3 API docs do not give a formal read-after-write/list-after-write matrix; treat
  list-after-write as **not clearly specified**.[^b2-consistency]
- B2's official S3 PutObject, UploadPart, CreateMultipartUpload, CompleteMultipartUpload, and
  DeleteObject references do not list `If-Match`/`If-None-Match`; no B2 doc promises conditional
  writes. Do not use B2 for create-once CAS keys without testing/confirming a guarantee (or without
  staging + external deduplication).[^b2-put][^b2-complete][^b2-delete]
- Native B2 uses SHA-1 for upload integrity: single-file upload requires it, large-file upload
  requires per-part SHA-1, and whole-file SHA-1 is optional; range downloads report no whole-file
  SHA-1. B2's S3 PutObject/UploadPart/CompleteMultipartUpload references do not list
  `x-amz-checksum-*`; S3 CRC32C/SHA-256 additional-checksum support is not established by the
  official docs. This is **unknown/unsupported for planning**.[^b2-large-files][^b2-file-info]
- B2 large files are 5 MB–10 TB with at least two parts, parts 5 MB–5 GB (last part at least 1
  byte), and S3 part numbers 1–10,000.[^b2-large-files]
- B2 buckets are versioned by default: deleting by name inserts a delete marker and older versions
  remain. S3 Lifecycle maps Expiration to hiding a version and NoncurrentVersionExpiration to
  deletion; lifecycle processing is eventually consistent in the
  background.[^b2-versions][^b2-lifecycle]
- New B2 accounts default to 500 upload/download requests per second, returning `503 SlowDown` on
  the S3 API (and 429 on the native API); no prefix-specific limit is documented.[^b2-limits]

### Ceph RGW

- Ceph RGW documents read-after-write and list consistency within a cluster (`HeadObject`,
  `GetObject`, `ListObjectsV2`, etc.); multisite propagation to remote sites is eventually
  consistent.[^ceph-consistency]
- Conditional writes are **release-dependent**. Squid 19.2.7/Tentacle release notes report fixes for
  conditional Delete, MultiDelete, and Put handling; current upstream source handles
  `If-Match`/`If-None-Match` on PutObject and CompleteMultipartUpload, and `If-Match` on
  DeleteObject (no `If-None-Match` on Delete). Conditional handling on CreateMultipartUpload was not
  found in the S3 handler. Verify the exact Ceph release before relying on
  this.[^ceph-squid][^ceph-source]
- Additional checksum support is release-dependent (work landed around Tentacle; check Squid
  backports). Upstream source supports CRC32, CRC32C, CRC64NVME, SHA1, and SHA256, with CRC32/CRC32C
  full-object or composite, CRC64NVME full-object, and SHA1/SHA256 composite-only for
  multipart.[^ceph-tracker][^ceph-checksum]
- Multipart non-last part size is configurable (default 5 MiB), part numbers are 1–10,000, and the
  single Put/CopyObject limit defaults to 5 GiB. Explicit max part/object limits were not located in
  the official docs; treat as **unknown**.[^ceph-config]
- Ranged GET is supported; presigned SigV2/SigV4 URLs are supported with `X-Amz-Expires` up to 7
  days, and presigning can be disabled globally.[^ceph-objectops][^ceph-auth]
- Lifecycle expiration runs in a daily asynchronous window. Deleted object data enters a GC queue
  (`rgw_gc_obj_min_wait` default 2 hours) and active readers extend it, so physical space
  reclamation trails logical deletion.[^ceph-lifecycle-metrics][^ceph-config]
- The bucket index is hash-sharded (default 11 shards, dynamic resharding around 100,000 objects per
  shard, up to 1,999 shards); resharding briefly blocks writes, not reads. Rate limits are
  bucket/user/anonymous and enforced per RGW instance, not per
  prefix.[^ceph-bucket-index][^ceph-resharding][^ceph-admin]

### Practical portability stance

If Monarch targets only Amazon S3 today, keep the provider-specific assumptions in one adapter and
test them explicitly. Do not let a backend abstraction assume AWS-only behavior such as full-object
SHA-256 multipart checksums, `If-None-Match` on presigned uploads, 5 GiB part limits, or Lifecycle
timing. Key design choices that survive the differences above are: immutable digest-shaped keys,
client-side digest verification, manifests that are single objects, local caches that treat missing
remote data as a miss, and GC with a grace window.

Open uncertainties worth resolving before implementation:

- Whether Amazon S3 accepts `If-None-Match` on a presigned PUT (the docs clearly require SigV4 for
  conditional writes but do not document presigned-upload conditional behavior).
- Whether the chosen S3-compatible provider supports create-once semantics and checksum algorithms
  for the exact deployed release.
- Whether provider multipart part-size equality (R2), part limits (MinIO), or versioning/lifecycle
  semantics (B2, Ceph) constrain the chunking and GC design.
- How a scheduler pins in-flight builds against shared-CAS GC without relying on S3 for multi-key
  leases.

## Source notes

Sources were accessed on 2026-12-31. Official AWS documentation describes Amazon S3; it does not
guarantee the behavior of S3-compatible services.

[^s3-consistency]:
    AWS,
    [What is Amazon S3? — Amazon S3 data consistency model](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html#ConsistencyModel),
    including atomic single-key updates, no multi-key atomic updates, last-writer-wins concurrent
    writes, and the 15-minute versioning propagation note.

[^s3-keys]:
    AWS,
    [Naming Amazon S3 objects](https://docs.aws.amazon.com/AmazonS3/latest/userguide/object-keys.html).

[^s3-performance]:
    AWS,
    [Best practices design patterns: optimizing Amazon S3 performance](https://docs.aws.amazon.com/AmazonS3/latest/userguide/optimizing-performance.html).

[^s3-list]:
    AWS, [ListObjectsV2](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html).

[^s3-putobject]:
    AWS, [PutObject](https://docs.aws.amazon.com/AmazonS3/latest/API/API_PutObject.html).

[^s3-conditional-writes]:
    AWS,
    [How to prevent object overwrites with conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html).

[^s3-conditional-deletes]:
    AWS,
    [How to perform conditional deletes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-deletes.html).

[^s3-conditional-reads]:
    AWS,
    [How to retrieve or copy objects based on metadata with conditional reads](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-reads.html).

[^s3-enforce-conditional]:
    AWS,
    [Enforce conditional writes on Amazon S3 buckets](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes-enforce.html).

[^s3-integrity]:
    AWS,
    [Checking object integrity for data uploads in Amazon S3](https://docs.aws.amazon.com/AmazonS3/latest/userguide/checking-object-integrity-upload.html).

[^s3-mpu]:
    AWS,
    [Uploading and copying objects using multipart upload in Amazon S3](https://docs.aws.amazon.com/AmazonS3/latest/userguide/mpuoverview.html).

[^s3-mpu-limits]:
    AWS,
    [Amazon S3 multipart upload limits](https://docs.aws.amazon.com/AmazonS3/latest/userguide/qfacts.html).

[^s3-upload-objects]:
    AWS,
    [Uploading objects](https://docs.aws.amazon.com/AmazonS3/latest/userguide/upload-objects.html).

[^s3-getobject]:
    AWS, [GetObject](https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetObject.html).

[^s3-download-objects]:
    AWS,
    [Downloading objects](https://docs.aws.amazon.com/AmazonS3/latest/userguide/download-objects.html).

[^s3-perf-guidelines]:
    AWS,
    [Performance guidelines for Amazon S3](https://docs.aws.amazon.com/AmazonS3/latest/userguide/optimizing-performance-guidelines.html).

[^s3-presigned]:
    AWS,
    [Download and upload objects with presigned URLs](https://docs.aws.amazon.com/AmazonS3/latest/userguide/using-presigned-url.html).

[^s3-sigv4-query]:
    AWS,
    [Authenticating requests: Using query parameters (AWS Signature Version 4)](https://docs.aws.amazon.com/AmazonS3/latest/developerguide/sigv4-query-string-auth.html).

[^s3-sigv4-header]:
    AWS,
    [Signature calculations for the Authorization header: Transferring a payload in a single chunk](https://docs.aws.amazon.com/AmazonS3/latest/developerguide/sig-v4-header-based-auth.html).

[^s3-security]:
    AWS,
    [Security best practices for Amazon S3](https://docs.aws.amazon.com/AmazonS3/latest/userguide/security-best-practices.html).

[^s3-versioning]:
    AWS,
    [Retaining multiple versions of objects with S3 Versioning](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Versioning.html).

[^s3-object-lock]:
    AWS,
    [Locking objects with Object Lock](https://docs.aws.amazon.com/AmazonS3/latest/userguide/object-lock.html).

[^s3-lifecycle-rules]:
    AWS,
    [Lifecycle configuration elements](https://docs.aws.amazon.com/AmazonS3/latest/userguide/intro-lifecycle-rules.html).

[^s3-lifecycle-delay]:
    AWS,
    [Setting an S3 Lifecycle configuration on a bucket](https://docs.aws.amazon.com/AmazonS3/latest/userguide/how-to-set-lifecycle-configuration-intro.html).

[^s3-lifecycle-expire]:
    AWS,
    [Expiring objects](https://docs.aws.amazon.com/AmazonS3/latest/userguide/lifecycle-expire-general-considerations.html).

[^s3-inventory]:
    AWS,
    [Cataloging and analyzing your data with S3 Inventory](https://docs.aws.amazon.com/AmazonS3/latest/userguide/storage-inventory.html).

[^s3-delete-objects]:
    AWS, [DeleteObjects](https://docs.aws.amazon.com/AmazonS3/latest/API/API_DeleteObjects.html).

[^s3-durability]:
    AWS,
    [Data protection in Amazon S3](https://docs.aws.amazon.com/AmazonS3/latest/userguide/DataDurability.html).

[^s3-sla]: AWS, [Amazon S3 Service Level Agreement](https://aws.amazon.com/s3/sla/).

[^s3-pricing]: AWS, [Amazon S3 pricing](https://aws.amazon.com/s3/pricing/).

[^s3-vpc-endpoint]:
    AWS,
    [Gateway endpoints for Amazon S3](https://docs.aws.amazon.com/vpc/latest/privatelink/vpc-endpoints-s3.html).

[^s3-vpc-pricing]: AWS, [Amazon VPC pricing — NAT Gateway](https://aws.amazon.com/vpc/pricing/).

[^s3-express]:
    AWS,
    [Differences for directory buckets](https://docs.aws.amazon.com/AmazonS3/latest/userguide/s3-express-differences.html).

[^cache-aside]:
    Microsoft Azure Architecture Center,
    [Cache-Aside pattern](https://learn.microsoft.com/en-us/azure/architecture/patterns/cache-aside).

[^remote-exec-api]:
    Remote Execution API,
    [remote_execution.proto](https://github.com/bazelbuild/remote-apis/blob/main/build/bazel/remote/execution/v2/remote_execution.proto),
    CAS digest verification requirements.

[^linux-rename]: Linux man-pages, [rename(2)](https://man7.org/linux/man-pages/man2/rename.2.html).

[^go-rename]: Go package documentation, [os.Rename](https://pkg.go.dev/os#Rename).

[^linux-fsync]: Linux man-pages, [fsync(2)](https://man7.org/linux/man-pages/man2/fsync.2.html).

[^linux-close]: Linux man-pages, [close(2)](https://man7.org/linux/man-pages/man2/close.2.html).

[^linux-unlink]: Linux man-pages, [unlink(2)](https://man7.org/linux/man-pages/man2/unlink.2.html).

[^linux-link]: Linux man-pages, [link(2)](https://man7.org/linux/man-pages/man2/link.2.html).

[^linux-mount]:
    Linux man-pages, [mount(8)](https://man7.org/linux/man-pages/man8/mount.8.html), `relatime`
    behavior.

[^bazel-diskcache]:
    Bazel source,
    [DiskCacheClient.java](https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/remote/disk/DiskCacheClient.java),
    including fsync before rename, mtime-based LRU, and index/action mtime ordering.

[^bazel-gc]:
    Bazel source,
    [DiskCacheGarbageCollector.java](https://github.com/bazelbuild/bazel/blob/master/src/main/java/com/google/devtools/build/lib/remote/disk/DiskCacheGarbageCollector.java).

[^bazel-caching]:
    Bazel, [Remote caching](https://bazel.build/remote/caching), disk-cache GC description.

[^nix-gc]: Nix, [nix-store --gc](https://nix.dev/manual/nix/stable/command-ref/nix-store/gc.html).

[^r2-consistency]:
    Cloudflare, [R2 consistency model](https://developers.cloudflare.com/r2/reference/consistency/).

[^r2-conditions]:
    Cloudflare,
    [R2 conditional operations](https://developers.cloudflare.com/r2/api/s3/conditional-operations/).

[^r2-api]:
    Cloudflare, [R2 S3 API compatibility matrix](https://developers.cloudflare.com/r2/api/s3/api/).

[^r2-uploads]:
    Cloudflare, [R2 upload objects](https://developers.cloudflare.com/r2/objects/upload-objects).

[^r2-limits]:
    Cloudflare, [R2 platform limits](https://developers.cloudflare.com/r2/platform/limits/).

[^r2-presigned]:
    Cloudflare, [R2 presigned URLs](https://developers.cloudflare.com/r2/api/s3/presigned-urls/).

[^r2-lifecycle]:
    Cloudflare,
    [R2 object lifecycles](https://developers.cloudflare.com/r2/buckets/object-lifecycles/).

[^r2-troubleshooting]:
    Cloudflare,
    [R2 troubleshooting](https://developers.cloudflare.com/r2/platform/troubleshooting/).

[^minio-deploy]:
    MinIO,
    [Deploy MinIO: Standalone](https://docs.min.io/minio/baremetal/installation/deploy-minio-standalone.html).

[^minio-expansion]: MinIO, [Expansion](https://docs.min.io/aistor/operations/scaling/expansion).

[^minio-compat]:
    MinIO, [S3 API compatibility](https://docs.min.io/aistor/developers/s3-api-compatibility).

[^minio-mpu-source]:
    MinIO source,
    [object-multipart-handlers.go](https://github.com/minio/minio/blob/master/cmd/object-multipart-handlers.go#L1020-L1032),
    [erasure-multipart.go](https://github.com/minio/minio/blob/master/cmd/erasure-multipart.go#L1101-L1125),
    and
    [erasure-object.go](https://github.com/minio/minio/blob/master/cmd/erasure-object.go#L1261-L1285).

[^minio-thresholds]:
    MinIO,
    [AIStor server thresholds](https://docs.min.io/aistor/reference/aistor-server/thresholds).

[^minio-go-sdk]: MinIO, [Go SDK API](https://docs.min.io/aistor/developers/sdk/go/api).

[^minio-lifecycle]:
    MinIO,
    [Lifecycle rule patterns](https://docs.min.io/aistor/administration/object-lifecycle-management/lifecycle-rule-patterns).

[^minio-objects]:
    MinIO,
    [Objects and versioning](https://docs.min.io/aistor/administration/objects-and-versioning).

[^minio-qos]: MinIO, [QoS](https://docs.min.io/aistor/administration/qos).

[^b2-consistency]:
    Backblaze,
    [B2 APIs and the hidden costs of S3 compatibility](https://www.backblaze.com/blog/design-thinking-b2-apis-the-hidden-costs-of-s3-compatibility)
    and [Cloud Storage files](https://www.backblaze.com/docs/cloud-storage-files).

[^b2-put]: Backblaze, [S3 PutObject](https://www.backblaze.com/apidocs/s3-put-object).

[^b2-complete]:
    Backblaze,
    [S3 CompleteMultipartUpload](https://www.backblaze.com/apidocs/s3-complete-multipart-upload).

[^b2-delete]: Backblaze, [S3 DeleteObject](https://www.backblaze.com/apidocs/s3-delete-object).

[^b2-large-files]:
    Backblaze,
    [Cloud Storage large files](https://www.backblaze.com/docs/cloud-storage-large-files).

[^b2-file-info]:
    Backblaze,
    [Cloud Storage file information](https://www.backblaze.com/docs/cloud-storage-file-information).

[^b2-versions]:
    Backblaze,
    [S3-compatible API: bucket versions](https://www.backblaze.com/docs/cloud-storage-s3-compatible-api-bucket-versions).

[^b2-lifecycle]:
    Backblaze,
    [S3 PutBucketLifecycleConfiguration](https://www.backblaze.com/apidocs/s3-put-lifecycle-configuration)
    and
    [B2 lifecycle execution](https://www.backblaze.com/blog/a-deeper-look-at-s3-compatible-lifecycle-rules-in-backblaze-b2).

[^b2-limits]: Backblaze, [Rate limits](https://www.backblaze.com/docs/cloud-storage-rate-limits).

[^ceph-consistency]:
    Ceph, [Bucket index](https://docs.ceph.com/en/latest/dev/radosgw/bucket_index/) and
    [Sync modules](https://docs.ceph.com/en/latest/radosgw/sync-modules/).

[^ceph-squid]: Ceph, [Squid release notes](https://docs.ceph.com/en/latest/releases/squid/).

[^ceph-source]:
    Ceph source, [rgw_rest_s3.cc](https://github.com/ceph/ceph/blob/main/src/rgw/rgw_rest_s3.cc).

[^ceph-tracker]: Ceph tracker, [issue 63951](https://tracker.ceph.com/issues/63951).

[^ceph-checksum]:
    Ceph source,
    [rgw_cksum.h](https://github.com/ceph/ceph/blob/main/src/rgw/rgw_cksum.h#L318-L414).

[^ceph-config]:
    Ceph,
    [RADOS Gateway configuration reference](https://docs.ceph.com/en/latest/radosgw/config-ref/).

[^ceph-objectops]:
    Ceph, [RGW object operations](https://docs.ceph.com/en/latest/radosgw/s3/objectops).

[^ceph-auth]:
    Ceph, [RGW S3 authentication](https://docs.ceph.com/en/latest/radosgw/s3/authentication/).

[^ceph-lifecycle-metrics]:
    Ceph, [RGW lifecycle metrics](https://docs.ceph.com/en/latest/radosgw/metrics).

[^ceph-bucket-index]:
    Ceph, [Bucket index](https://docs.ceph.com/en/latest/dev/radosgw/bucket_index/).

[^ceph-resharding]:
    Ceph, [Dynamic resharding](https://docs.ceph.com/en/latest/radosgw/dynamicresharding/).

[^ceph-admin]: Ceph, [RGW admin guide](https://docs.ceph.com/en/latest/radosgw/admin/).
