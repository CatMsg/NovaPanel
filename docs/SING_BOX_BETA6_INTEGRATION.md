# sing-box v1.15.0-beta.6 integration

The panel embeds the official `github.com/sagernet/sing-box v1.15.0-beta.6`
module at commit `ad93cbc1c4088f025dcc57842f66e76cb8c29085`. The official
Go module ZIP SHA-256 is
`e2cb705650137ded6c59c77039c909415be7cbef52c85fd909254762db97fe15`.
The module checksum is `h1:q1jIKoRpbUxQ68qkr0TfDBOXitOQpsjkxLn4lvlalgM=`
and the go.mod checksum is `h1:TZqVZBpJ2GL7zz3eCOJwtvkrRMtqsEh1O4WXZEtEMco=`.

The tree contains all 1,348 official files and one pinned panel regression
test. Six official files differ from the authenticated archive:

- `protocol/masque/server.go` and `transport/masque/server.go`: the existing
  identity observer, custom authentication and address/route policy hooks.
- `adapter/router.go`, `route/rule/rule_set.go`,
  `route/rule/rule_set_local.go`, and `route/rule/rule_set_remote.go`: DNS
  diagnostic context metadata and revision tracking, adapted to upstream's
  atomic rule-set snapshots. Updates and clears are serialized with the
  existing callback mutex and publish the revision with the snapshot.

## Migration

- Existing CCM and OCM rows remain in storage. Runtime generation skips them.
  The panel allows deletion and prevents new registrations.
- Convert legacy MASQUE capsule flags by inverting their value. Translate
  Naive session receive windows to connection receive windows. Reject
  conflicting values. Review legacy Tailcat IP overrides manually.
- MASQUE route grants must use canonical, non-default prefixes disjoint
  from the tunnel pool and other grants. Empty grants authorize no extra routes.
  Inactive users retain their saved grants to avoid conflicting routes when
  they resume. Clear the grant or remove the inbound binding to reassign it.
  Inactive accounts remain excluded from the runtime user list.
- Plain outbound tags remain valid. Parameterized WireGuard peers and
  Tailscale exits resolve at startup. Restart the core when changing
  active providers or adding references that require a new instance.

## Verification

Run `go run scripts/verify-sing-box.go` to verify the source, replay both
patches, and check the retained test and Cronet version. Run
`bash scripts/test-sing-box-race.sh` for concurrency checks and
`bash scripts/go-test-packages.sh` for the panel suite. Keep the beta.1
integration record for reproducing older versions.
