+++
title = "Crypto Providers"
chapter = false
weight = 30
pre = "<b>5. </b>"
+++

## Selecting a provider

With Mythic's external crypto-provider API, select
`provider:<service>:<scheme>` in the HTTP or TCP profile's `AESPSK` parameter.
The builder selects the implementation's Go build tag and embeds its scheme
and opaque provider configuration into the profile's compile-time settings.

Implementations register a session factory from a build-tagged file in
`pkg/cryptoprovider`, alongside a provider-specific builder registration in
`poseidon/agentfunctions`. Adding a provider does not require transport changes.

## Linking TCP agents

When a parent links a TCP child, it learns which callback the connection belongs
to from one of Mythic's replies: the reply to the child's check-in if the child
is new, or to its first message if it already has a callback. If the parent uses
a crypto provider and Mythic replaces the reply that carries it with an error,
the parent never learns. Mythic replaces a reply the provider cannot seal, for
example one over the provider's message limit because large tasks waited for the
child or its own P2P children while it was unlinked. It also replaces a reply
whose processing a Mythic restart interrupted. The parent then drops everything
Mythic sends the child, `unlink_tcp` cannot find the child, and the child and
its P2P children stay unreachable. The event-log warning about the replaced
reply names the parent, not the child. Run `link_tcp` for the child again: the
reply to the new connection's first message tells the parent the child's
callback. Tasks sent to the child or its P2P children before then stay in "agent
processing" unless Mythic marked them failed with the replaced reply; issue them
again.

## Beaconcrypt

Beaconcrypt supports Linux and macOS `AMD_x64` and `ARM_x64` executables
(`mode=default`) with one HTTP or TCP profile and `static` and `garble` disabled.
Choose **beaconcrypt** in the C2 profile's Encryption Type selector; its API
value is `provider:beaconcrypt:beaconcrypt`. Poseidon advertises the single
`beaconcrypt` scheme, which names the server protocol. The
`beaconcrypt_backend` build parameter selects the client implementation:
`native` (the default) or `wasm`. Both use the same agent imports, constructors,
protocol and campaign identity, and adding a backend needs no provider change.

### Message sizes

Message sizes follow the provider session's plaintext limit, which for
Beaconcrypt is its fixed 32 MiB frame less the frame's own overhead. The agent
enforces it before encrypting. An HTTP poll larger than that is split into
several messages, sent back to back, and an HTTP response is read only up to
one frame of that size. Mythic puts every task a poll asks for into one reply,
and a reply larger than one frame cannot reach the agent, so a Beaconcrypt HTTP
agent asks for one task per request. While tasks keep arriving, it requests
the next one at once, and everything queued arrives with the same poll. Once a
poll has received about one frame of replies, the remaining tasks wait for the
next poll. A task too large for a frame on its own cannot be delivered, and
Mythic marks it failed. A TCP P2P agent receives its tasks through its parent,
all in one message. If that message, or a parent's reply that carries it, is
too large for a frame, Mythic marks those tasks failed. A single task response
that cannot fit is replaced by
an error for that task. A TCP P2P agent bounds what it produces itself to the
size that still fits after four parents have each base64-encoded it and added
their own framing, about 10 MiB with Beaconcrypt; delegates are forwarded up to
the full limit. Any other item too large to send, such as a delegate,
SOCKS data or an alert, is dropped, and the agent reports it to the operator
with one warning in Mythic's event log per message. The warning names the
dropping callback, the number and size of each kind of item, and the P2P
children whose delegates were lost, but none of their contents. Content from
more than four hops down can be dropped this way. So can messages from a P2P
child without a crypto provider, which has no size budget of its own, when it
relays through a provider egress.

### Recovery

A Beaconcrypt agent resends each registration and check-in unchanged until it
gets an authenticated reply, and Mythic answers an identical retry from the
result it saved. If registration still fails after at least three attempts
spread over at least two minutes, the agent starts again with a fresh
registration and session ID. A check-in that keeps failing for ten minutes does
the same, after Mythic's own recovery of an abandoned check-in has had its
chance. A registration response that fails authentication was damaged or forged
on the way, and the library cannot use its registration again, so the agent
starts again at once. The agent takes its staging UUID from the authenticated
part of the response only. Each restart can leave one unused session with the
provider. Over HTTP
the agent waits up to 90 seconds for a reply to start arriving; a TCP P2P agent
waits for its parent's next poll, however long the parent sleeps.

### Versions

Agents link Beaconcrypt v0.7.4 through the `github.com/0xd6cb6d73/beaconcrypt/go`
module and require a provider built on Beaconcrypt v0.7. Its version 2
`provider_config` carries `server_mldsa_public_key`, the server's 1,952-byte
ML-DSA-65 key, which agents pin beside the Ed25519 identity key to authenticate
the registration response. The builder accepts exactly material version 2 and
fails the build for any other. The provider changes that version with every
Beaconcrypt release whose agents cannot talk to it, so a mismatched agent and
provider are refused at build time instead of failing at registration.

### Native backend

The native backend uses SHA256-verified GitHub release libraries. Linux amd64
and arm64 payload containers include libraries for all four targets. The v0.7.4
macOS native archives target macOS 10.12 on Intel and 11.0 on Apple Silicon,
within osxcross's default deployment target, so Beaconcrypt macOS payloads use
the same deployment target as other Poseidon macOS builds. Manual native builds need Go,
curl and the target's C compiler; run
`Payload_Type/poseidon/scripts/build-native.sh` with `linux amd64`,
`linux arm64`, `darwin amd64`, or `darwin arm64`. A Rust toolchain is not
required. Target archives are kept separately under
`POSEIDON_BEACONCRYPT_NATIVE_TARGET` (default `.build/beaconcrypt-native-target`).
Pins live in `scripts/beaconcrypt-releases.txt`; verified cached archives work
offline. For native macOS builds the builder copies the binding into a private
module directory and adds the target library there. The original Go module
cache is not edited. When manually replacing a native archive at the same
module version, clear Go's build cache once so Go relinks it.

### WASM backend

The WASM backend embeds Beaconcrypt's prebuilt WASM in the executable and runs
it with wazero. Builds require Go 1.25 or later, and need no Beaconcrypt native
archive or Rust toolchain.
Poseidon's other dependencies still use CGO, so this choice keeps CGO enabled
and adds `beaconcrypt_wazero` to the build tags. It removes the native archive's
macOS deployment minimum; the Go toolchain, wazero and Poseidon's other
libraries still determine supported operating system versions. An older macOS
runtime has not been tested by this integration.

The builder downloads a complete Beaconcrypt Go module bundle, validates its
pinned archive SHA256, manifest and source hashes, and stages it outside the Go
module cache under `POSEIDON_BEACONCRYPT_WASM_TARGET` (default
`.build/beaconcrypt-wasm`). A separate modfile for each build selects that module.
The agent's Go sources, `go.mod` and `go.sum` stay unchanged. Downloads happen
only while building; the resulting agent needs no external WASM file or runtime
download. The published v0.7.4 bundle is pinned in
`scripts/beaconcrypt-wasm-releases.txt`. The payload container bakes it, with
all four native archives, into `/opt/poseidon` when the image is built, so
payload builds need no network access. Outside the container, the builder
downloads the pinned bundle the first time a WASM build is requested. To
override it with an explicitly verified local bundle:

```sh
export POSEIDON_BEACONCRYPT_WASM_BUNDLE=/absolute/path/beaconcrypt-go-v0.7.4-wasm.tar.gz
export POSEIDON_BEACONCRYPT_WASM_SHA256=<independently-verified-archive-sha256>
```

The bundle's version must match the agent's required Beaconcrypt module version.
A local path always requires its SHA256; it does not fall back to a download if
the file is missing or invalid.

Set local bundle environment variables in the payload container, not on the
agent's target machine.

### Tests

Run `python3 scripts/test_stage_wasm.py` and
`go test ./poseidon/agentfunctions` from `Payload_Type/poseidon` to check bundle
validation and build configuration. To compile the unchanged HTTP agent and
run its provider tests against the pinned release, run:

```sh
POSEIDON_TEST_WASM_BUILD=1 go test -v -count=1 \
  -run '^TestBeaconcryptWasmReleaseBuild$' ./poseidon/agentfunctions
```

To test a local bundle, set the two bundle variables above and run:

```sh
POSEIDON_TEST_WASM_BUILD=1 go test -v -count=1 \
  -run '^TestBeaconcryptWasmLocalBundleBuild$' ./poseidon/agentfunctions
```

### Redistribution

Beaconcrypt includes generated EverCBOR code under Apache-2.0. Include the
notices in `Payload_Type/poseidon/licenses/Beaconcrypt-NOTICE.txt` and the
accompanying license texts when redistributing Beaconcrypt-enabled agents.
