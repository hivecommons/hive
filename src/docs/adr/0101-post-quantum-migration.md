# ADR-0101: Post-quantum migration path for RSA and classical public-key use

Status: Proposed

Tracking: hivecommons/hive#21361. Machine-readable inventory: [rsa-inventory.csv](rsa-inventory.csv) (rows R01–R37, columns: file:line, purpose, algorithm, role, controller, key lifetime, exposure class, migration option). This record is design only: no code, key, or configuration changes ship with it.

## Context

**The rumor is unverified.** A claim that RSA-2048 has been broken circulated in late 2026. Searches on 2026-12-04 found no primary source and no published factorization of an RSA-2048 key. Secondary write-ups state that no verified practical break exists and that the real, verified developments are AI-assisted factoring records at 862 and 896 bits ([Terra Security](https://www.terra.security/blog/ai-did-not-break-rsa-2048), [CISO AI brief](https://cisoai.au/brief/rsa-2048-is-not-broken)). Treat the rumor as UNVERIFIED and RSA-2048 as not known to be broken classically. It is still a useful forcing function: Hive had no written inventory (see [Inventory summary](#inventory-summary)).

**The threat that is real is quantum.** Shor's algorithm breaks RSA, ECDSA, EdDSA and finite-field/elliptic-curve Diffie-Hellman on a cryptographically relevant quantum computer (CRQC); symmetric 256-bit keys and HMAC-SHA-256 are only weakened by Grover to roughly 128-bit effective strength. Two exposure classes drive priority:

- **Harvest-now-decrypt-later (HNDL):** recorded key-exchange traffic can be decrypted later. Applies to TLS/SSH key exchange, not to signatures.
- **Forge-in-future:** a signature is forgeable once the signing key can be recovered. Matters for long-lived keys and long-retained signed evidence; short-lived tokens only matter if the key is broken before the token expires.

**Standards timeline (verified).** NIST IR 8547 (final, October 2026, [csrc.nist.gov/pubs/ir/8547/final](https://csrc.nist.gov/pubs/ir/8547/final), PDF [NIST.IR.8547.pdf](https://nvlpubs.nist.gov/nistpubs/ir/2026/NIST.IR.8547.pdf)) lists RSA, ECDSA, EdDSA and DH/MQV at ≥112-bit strength as deprecated after 2030 and disallowed after 2035. **Consequence for this ADR: ES256 and Ed25519 are not quantum-safe.** Moving off RSA to ECC buys agility, smaller keys and speed, not post-quantum safety; only ML-DSA/ML-KEM (or hybrids) do.

**Ecosystem status (verified 2026-12-04).**

| Need | Status | Source |
| --- | --- | --- |
| Go ML-KEM | crypto/mlkem since Go 1.24; X25519MLKEM768 on by default in crypto/tls (GODEBUG tlsmlkem=0 reverts) | [Go 1.24 notes](https://go.dev/doc/go1.24) |
| Go hybrid P-256/P-384 KEMs | SecP256r1MLKEM768 and SecP384r1MLKEM1024 on by default since Go 1.26 | [Go 1.26 notes](https://go.dev/doc/go1.26) |
| Go ML-DSA | crypto/mldsa, crypto/x509 ML-DSA keys and signatures, and TLS 1.3 MLDSA44/65/87 signature schemes in Go 1.27 | [Go 1.27 notes](https://go.dev/doc/go1.27); latest stable go1.27.4 per [go.dev/dl](https://go.dev/dl/?mode=json) |
| JOSE/COSE ML-DSA | RFC 9964 | [datatracker](https://datatracker.ietf.org/doc/draft-ietf-cose-dilithium/) |
| X.509 ML-DSA | RFC 9881 | [datatracker](https://datatracker.ietf.org/doc/rfc9881/) |
| TLS 1.3 hybrid KEM | RFC 10024 (ecdhe-mlkem); pure ML-KEM draft-ietf-tls-mlkem-11 still an active draft | [RFC 10024](https://datatracker.ietf.org/doc/draft-ietf-tls-ecdhe-mlkem/), [draft](https://datatracker.ietf.org/doc/draft-ietf-tls-mlkem/) |
| OpenPGP | RFC 9980 | [datatracker](https://datatracker.ietf.org/doc/draft-ietf-openpgp-pqc/) |
| Sigstore/cosign | PQC announced as a separate ML-DSA-rooted stack; no stable cosign release asserted here (UNVERIFIED) | [Sigstore blog, Oct 2026](https://blog.sigstore.dev/pqc-sigstore/) |

Hive builds with go 1.26.11 (src/go.mod:3), so hybrid TLS KEMs are already available, but ML-DSA needs a toolchain bump to Go 1.27.

### Inventory summary

Full detail is in [rsa-inventory.csv](rsa-inventory.csv). Methodology: grep over the default branch of every public hivecommons repo and over hivecommons/hive v6 (6534434b4) for crypto/rsa, RS256, ssh-rsa, rsa-sha256, PEM, tls.Config, cosign, gpg, cert-manager, ssh, HMAC and Ed25519/ECDSA; hivecommons/vexa (a fork) was not audited. hivecommons/crux is a mirror of hive src/crux (its latest commit is "sync: hive@7c9959a42d3c (src/crux)"), so crux findings are cited under src/crux.

RSA rows (R01–R19): **19**. By who controls the algorithm: **7 hive-controlled** (R01–R06 plus R18 where hive requests the certificate and a CA signs it; R05 and R06 also depend on an external verifier), **11 external-constrained** (R07–R17: GitHub App JWT, Google service account, OCI API signing, GitHub Actions OIDC, IdP id_tokens), **1 documentation-only** (R19). Other classical public-key use (ECDSA, Ed25519, Sigstore-managed, package signing, TLS) is rows R20–R32; symmetric rows R33–R34 need no migration.

Hive-controlled RSA signers (and where the code sits):

| Use | Code | Notes |
| --- | --- | --- |
| Forgejo integration JWT, RS256, ≥2048-bit | src/crux/forgejwt/forgejwt.go:53-54, src/crux/forgejwt/forgejwt.go:165-176 | served at src/pkg/dashboard/server.go:2045-2046 |
| Agent token mint, RS256, generated 2048-bit | src/pkg/mint/mint.go:51, src/pkg/mint/mint.go:62 | verify allow-list RS256 only, src/pkg/mint/mint.go:204-209 |
| DKIM for reply mail, RSA ≥2048 or Ed25519 | src/pkg/hub/mail_reply_smtp.go:89-90, src/pkg/hub/mail_reply_smtp.go:597-602 | |
| Substrate token verifier, ES256 and RS256 | src/crux/sandbox/substratebroker/verify.go:76-77 | already ES256-capable |

External-constrained RSA: GitHub requires RS256 for App JWTs ([GitHub docs](https://docs.github.com/en/enterprise-cloud@latest/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app)); hive signs at src/pkg/github/app.go:186-191 and the helper script bin/gh-app-token.sh:26-28. Google service-account assertions are RS256 at src/pkg/knowledge/connector/googlemeet.go:361-402, OCI request signing is rsa-sha256 at src/pkg/hub/oci_fss.go:40 and src/pkg/hubbackup/objectstore.go:55, and GitHub Actions OIDC tokens are verified RS256-only at src/pkg/github/integration_producer_keys.go:125-143 and src/pkg/dashboard/actions_oidc.go:323. IdP id_tokens are accepted only for RS*/PS* at src/pkg/auth/oidc_provider.go:341-361, so even an IdP that moves to ES256 or ML-DSA would be rejected by hive today.

TLS: no tls.Config in the tree sets CurvePreferences or CipherSuites (grep over src/), so Go defaults apply and hybrid X25519MLKEM768 is negotiated whenever the peer supports TLS 1.3 and the hybrid. Explicit floors are TLS 1.2 (for example src/crux/proxy/sandbox_read_relay.go:204-206). Several configs set no MinVersion (rows R31). No GODEBUG tlsmlkem override was found. Builds are static: CGO_ENABLED=0 at src/Dockerfile:82-89 and src/Dockerfile.contributor:49-51, and in crux's .goreleaser.yaml:18.

Not found: ssh-rsa or ssh-keygen usage in scripts and Dockerfiles; age or sops usage; commit signing (agent workspaces force commit.gpgsign=false at src/crux/pushbroker/workspace_config.go:39); privateKey.algorithm in cert-manager manifests. The HMAC-SHA-256 webhook checks (R33) are symmetric and treated as quantum-safe at 256-bit keys. Not verifiable from the tree: the Go implementation of the X25519 wrap-key described in the design doc hivecommons/docs docs/content/hive/design/master-delivery-wrapped.md (no crypto/ecdh use found on v6) — UNVERIFIED.

## Options considered

1. **Go standard library** (crypto/mlkem, crypto/mldsa, crypto/tls, crypto/x509). No new dependency, static-build friendly, maintained with the toolchain. ML-DSA requires Go 1.27 ([notes](https://go.dev/doc/go1.27)). FIPS 140-3 validation status of the Go 1.27 ML-DSA module is UNVERIFIED.
2. **cloudflare/circl** ([repo](https://github.com/cloudflare/circl)): pure Go; contains kem/mlkem, kem/hybrid, kem/xwing, sign/mldsa, sign/slhdsa per the repository tree (checked via the GitHub API 2026-12-04; last push 2026-11-20). License is reported as NOASSERTION by GitHub (read LICENSE before adoption — UNVERIFIED). Only useful if ML-DSA is needed before a Go 1.27 bump.
3. **liboqs / oqs-provider** ([liboqs](https://github.com/open-quantum-safe/liboqs), [oqs-provider](https://github.com/open-quantum-safe/oqs-provider)): C library and OpenSSL 3 provider; its README describes OQS integrations as prototype and keeps non-NIST algorithm names unstable. Requires cgo or OpenSSL; fits non-Go consumers only.
4. **IBM/mlca** ([repo](https://github.com/IBM/mlca)): evaluated below.

### IBM/mlca assessment

Facts from the GitHub API and README on 2026-12-04:

| Aspect | Finding |
| --- | --- |
| License | Apache-2.0 |
| Language and bindings | C (762 KB), CMake, Python test scripts, shell; builds with CMake and a C99 compiler to libmlca.a and libmlca_shared.so; **no Go binding, no go.mod, no cgo wrapper in the tree** |
| Algorithms | ML-KEM-768/1024, ML-DSA-44/65/87, plus pre-standard Kyber and Dilithium round 2/3 variants |
| API | algorithm-independent KEM/signature API via mlca2.h, confirmed in the README; stability promise not stated (UNVERIFIED) |
| Maintenance | 16 commits in total, 2 contributors beyond a bot, last push 2026-09-29, 5 stars, 2 forks, 1 open issue, **no tags or releases**, no SECURITY.md |
| Assurance | NIST KAT, ACVP, Wycheproof, valgrind constant-time and sanitizer tests are documented; **no FIPS 140-3 validation claim in the README** (zero matches for FIPS validation/CMVP) |
| Supply-chain fit | Hive ships CGO_ENABLED=0 static binaries (src/Dockerfile:82-89, src/Dockerfile.contributor:49-51). Adopting mlca means cgo, a C toolchain in every build stage, per-arch cross-compilation, and the hive-contributor image (src/Dockerfile.contributor:78) gaining a native library. Pre-standard Kyber/Dilithium variants enlarge the surface for misuse. |

**Verdict: AVOID as a dependency of hive's Go code; WATCH for non-Go consumers.** Reasons: (1) no Go binding, so adoption forces cgo and breaks the static, cross-compiled build model; (2) the capability it offers is already in the Go standard library (crypto/mlkem since Go 1.24, crypto/mldsa in Go 1.27), with toolchain-level maintenance and security response; (3) no releases or versioned API, a very small maintainer base, and no FIPS validation, so it gives none of the compliance benefit that would justify the cost. Revisit if a native (C or Python) component needs ML-KEM/ML-DSA, or if a tagged release with a stability policy and a Go binding appears.

## Decision

Proposed. Adopt the Go standard library as the only PQC implementation for Go code, migrate in phases, and make algorithm choice data-driven rather than hard-coded. ES256/Ed25519 is a stepping stone (agility, smaller keys), not the destination.

- **P0 — Crypto agility (design and small refactors, no algorithm change).** Replace hard-coded single-algorithm paths with an allow-list plus a "kid/alg" lookup, following the substratebroker verifier that already accepts ES256 and RS256 (src/crux/sandbox/substratebroker/verify.go:303). Targets: forgejwt, mint verify (src/pkg/mint/mint.go:204-209), hubbackup/OCI signing selection (external algorithm stays), and the IdP allow-list at src/pkg/auth/oidc_provider.go:361. Publish rotation overlap: the Forgejo key-list paths are pinned by third parties, so add keys alongside rather than replace them.
- **P1 — Move self-controlled signers off RSA** (R01–R04, DKIM R06) to ES256/Ed25519 behind P0 negotiation, after confirming each verifier (Forgejo, cloud STS, receiving MTAs) accepts it (all UNVERIFIED today). Set explicit ECDSA for cert-manager Certificates (R18).
- **P2 — TLS hybrid KEM everywhere Go supports it.** Nothing to enable on go 1.26.11: do not set CurvePreferences, do not set tlsmlkem=0, and add MinVersion TLS 1.3 only where both ends are Go. Add a probe test that asserts the negotiated group on the sandbox relays and substrate gateway (a CI change, to be proposed separately).
- **P3 — ML-DSA signatures.** Bump the toolchain to Go 1.27, then add ML-DSA (preferably hybrid with Ed25519 for one release cycle) for hive-issued long-retention signatures first: evidence bundles (src/pkg/evidence/sign.go:64), delegation keys (src/pkg/delegation/publish.go:50), hub cookie and SSO (src/pkg/hub/hub_cookie.go:207, src/pkg/hub/spoke/sso.go:137), then JWTs using RFC 9964 and X.509 using RFC 9881. Container and release signing follows Sigstore's PQC stack when cosign ships stable support.
- **External-constrained paths** (GitHub App JWT, Google, OCI, GitHub Actions OIDC, IdPs): track upstream; nothing hive can do unilaterally. Mitigations meanwhile: key custody (R08, R10), short JWT lifetimes (10 minutes at src/pkg/github/app.go:25), and hive-side PQ countersignature of archived evidence (R15).

Suggested timeline against NIST IR 8547: P0–P2 before 2027-06; P3 hive-issued signers by 2029; external paths as vendors allow; no quantum-vulnerable public-key use in hive-controlled paths by 2030 (the NIST deprecation line).

## Consequences

- No quantum-safe claim is made for ES256/Ed25519; the benefit of P1 is agility only and must be described that way.
- HNDL exposure is already mostly mitigated for Go TLS by stdlib defaults; the residual HNDL surface is distro-provided OpenSSH/OpenSSL and Node in the contributor image (UNVERIFIED versions).
- ML-DSA signatures and keys are much larger than classical ones ([Sigstore blog](https://blog.sigstore.dev/pqc-sigstore/)), which affects JWT size, cookies and header limits and must be sized in P3.
- Hive's own static builds stay cgo-free; mlca is explicitly not adopted.
- Risks: verifiers that reject non-RS256 tokens; pinned third-party verifiers for served key lists; external parties moving slower than NIST dates. Each is tracked as a row in the inventory.
- Corrections welcome: everything marked UNVERIFIED in this record and the CSV is a lead, not a finding.
