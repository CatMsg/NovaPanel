# sing-box v1.15.0-beta.1 integration

The panel embeds the official `github.com/sagernet/sing-box v1.15.0-beta.1`
module at commit `f2f39e661e5cdc0afa08e5b5a35a2b8a0b736798`. The official
Go module ZIP SHA-256 is
`ce6e213410995e7f4b8db0363c1d515e81a91bbf5d7707ec908729a17cbad20a`.
The module checksum is `h1:kBRYNCY4aPsi150mlONmqf0p2orfcmz3t/RGQRJcDmc=`
and the go.mod checksum is `h1:weTD5lhAF/DgdW+jkNkFUX0U1DMMBaZoELT95AAOK9E=`.

The tree contains all 1,585 official files and one pinned panel regression
test. Six official files differ from the authenticated archive:

- `protocol/masque/server.go` and `transport/masque/server.go`: the existing
  identity observer, custom authentication and address/route policy hooks.
- `adapter/router.go`, `route/rule/rule_set.go`,
  `route/rule/rule_set_local.go`, and `route/rule/rule_set_remote.go`: DNS
  diagnostic context metadata and revision tracking, adapted to upstream's
  atomic rule-set snapshots. Updates and clears are serialized with the
  existing callback mutex and publish the revision with the snapshot.

The prior URLTest race patch is not carried forward: this upstream version
uses atomic `common.TypedValue` for selected outbounds. The prior integration
history is retained in `SING_BOX_MASQUE_INTEGRATION.md`.

The patches are `patches/sing-box-v1.15.0-beta.1-masque-integration.patch`
and `patches/sing-box-v1.15.0-beta.1-rule-set-diagnostics.patch`. Their exact
SHA-256 digests, baseline and patched file hashes, module sums, ZIP hash,
file inventory and Cronet pin are enforced by `scripts/verify-sing-box.go`.
Do not update pins without reviewing the full upstream delta and patch replay.

Upstream now initializes the implicit DNS fallback during construction but
constructs fallback outbounds first. `route.default_domain_resolver: local`
with no explicit DNS servers would therefore fail before that fallback exists.
The panel migrates this specific formerly valid case to an explicitly named
local DNS server, preserving string and object forms of the resolver. Existing
DNS server lists and explicit `dns.final` are not modified.

The canonical feature-tag, race, source-verification, Mihomo MASQUE and Snell
gates remain documented in `SING_BOX_MASQUE_INTEGRATION.md`. A green local
test is not evidence of a public network deployment or real router traffic.
