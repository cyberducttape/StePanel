# Container registry allowlist

Build containers run code from an image, so StePanel limits which images they
may use. The rules apply to the rootless Podman build runner: `/api/runner/build`
and release pipelines (`/api/deployments/run`). They do not apply to containers
you start outside StePanel.

## What is checked

| Check | Where | Setting | Default |
| --- | --- | --- | --- |
| The registry is on the allowlist | Panel | `STEPANEL_RUNNER_ALLOWED_REGISTRIES` | `docker.io,ghcr.io,quay.io` |
| The image is pinned to a `sha256:` digest | Panel and `stepanel-runnerctl` | None; always required | Required |
| The repository is on the allowlist | Panel | `STEPANEL_RUNNER_ALLOWED_IMAGES` | Unset: any repository on an allowed registry |
| The pulled image is not too large | `stepanel-runnerctl` | `STEPANEL_RUNNER_MAX_IMAGE_BYTES` | 5 GiB |

`STEPANEL_RUNNER_NETWORK_MODE` controls the network of the build itself: `none`
(default) or `egress`.

The panel parses references with `github.com/distribution/reference`
(`container.go`), so `node@sha256:…` means `docker.io/library/node@sha256:…`.

## Configure it

Edit `/etc/ste-panel.env` and restart `stepanel` and `stepanel-worker`:

```sh
STEPANEL_RUNNER_ALLOWED_REGISTRIES=docker.io,ghcr.io,registry.example.com
STEPANEL_RUNNER_ALLOWED_IMAGES=docker.io/library/node,ghcr.io/acme/*
STEPANEL_RUNNER_MAX_IMAGE_BYTES=5368709120
```

- Both lists are comma-separated, and case is ignored.
- Setting the registry list replaces the default list.
- An image entry is either an exact `registry/namespace/repository` or
  `registry/namespace/*` for every repository directly in that namespace. Other
  wildcards are not supported. Docker Hub's official images are in the `library`
  namespace.
- The settings apply to the whole host. There are no per-site overrides.

## What it does not protect against

- A compromised image on an allowed registry. A digest fixes the content; it
  does not show that the content is safe.
- Vulnerable packages in an image. StePanel does not scan images.
- Unsigned images. Signatures and provenance are not checked.

Builds run rootless, as the site's user, within the site's resource limits. See
[SECURITY.md](SECURITY.md) and [SHARED_HOSTING.md](SHARED_HOSTING.md).
