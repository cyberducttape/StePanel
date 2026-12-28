# Release channels

StePanel uses separate versioned and development channels:

| Tag | Audience | Publication rule |
| --- | --- | --- |
| `vMAJOR.MINOR.PATCH-beta.N` | Experienced administrators evaluating a versioned build | Requires exact-source release checks and the fresh-host recovery smoke. The GitHub release remains marked as a prerelease. |
| `vMAJOR.MINOR.PATCH` | Production deployments | Requires every mandatory production gate in [`V1_PRODUCTION_GATES.md`](V1_PRODUCTION_GATES.md) to report GO, in addition to the exact-source checks. |
| Edge, nightly, and source | Development and evaluation | These are not stable release artifacts and must not be presented as production-certified. |

The release workflow builds artifacts once, verifies and attests those exact
files, uploads them to a draft release, downloads them again for byte-for-byte
comparison, and only then promotes the release. A failed run leaves the
release in draft state so the same tag can be retried. `overwrite_files` lets
the retry replace assets from that tag with the newly verified build.

Stable publication is deliberately controlled by the authoritative production
gate document. The workflow rejects a stable tag while that document says
NO-GO. A beta tag does not change or bypass any installer safety checks; it
describes release maturity and remains a prerelease on GitHub.
