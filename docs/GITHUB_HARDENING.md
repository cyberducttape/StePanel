# GitHub repository hardening

Some security controls are account or repository settings and cannot be
enabled by a committed file. For the public StePanel repository, enable these
settings under **Settings → Code security and analysis**:

- Dependabot alerts and security updates
- Secret scanning and push protection
- Code scanning using the CodeQL workflow in this repository
- Private vulnerability reporting

Under **Settings → Rules → Rulesets**, the active `stepanel` ruleset targets
`~DEFAULT_BRANCH` and strictly requires these checks:

- `test`
- `Analyze Go`
- `Race tests (sharded)`
- `ui-e2e`

It also blocks branch deletion and non-fast-forward updates. Verify the
*effective* rules for `main` after changing ruleset conditions; a ruleset can
exist without matching the default branch. For example:

```sh
gh api repos/cyberducttape/StePanel/rules/branches/main
```

The current ruleset does not require a pull request, approving review, or
resolved conversations. Add those rules if the repository has enough
independent reviewers to keep merges practical.

For releases, verify that GitHub displays the build provenance attestation and
SBOM on the release page. Pin production deployments to a reviewed release
digest rather than `latest`.
