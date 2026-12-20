# PHP route under customer home — reproduced and fixed (`ad6fa84b`)

**Date:** 2026-12-20  
**Failing source:** `f364c248`  
**Fix source:** `ad6fa84b`  
**Host:** Disposable local Rocky Linux 9 KVM guest, SELinux enforcing, ext4 user and project quotas on `/home` and `/var/www`  
**Result:** Install smoke passed; capacity preflight failed before scale-out; root cause reproduced and a targeted fix manually validated

## Failure

The exact-source install phase passed with 24 smoke and matrix checks. The
capacity phase stopped after creating one representative PHP site. Its
database-backed PHP request returned the default `Site ready` response instead
of JSON, so the profile created no remaining sites and took no capacity
measurements.

The probe existed under the API-returned document root
`/home/cap-000/public_html/stepanel-capacity-db.php`. It had the expected
`httpd_user_content_t` SELinux label. SELinux was enforcing, and the guest
kernel journal contained no matching AVC denial.

## Cause

Caddy runs as `caddy` with `ProtectHome=yes`. The managed route correctly
served files through its isolated bind view at
`/var/www/.stepanel-caddy-views/cap-000/public_html`, but its `php_fastcgi`
block set `root` to `/home/cap-000/public_html`. Caddy could not inspect that
path in its service mount namespace. The PHP file matcher therefore treated
the probe as missing and rewrote the request to the site's default
`index.php`.

On the disposable guest, a temporary `ProtectHome=read-only` override made
the request execute, confirming the namespace interaction. The override was
removed. With `ProtectHome=yes` restored, a route using the isolated view for
the PHP file matcher and passing the matcher's relative script path under the
canonical home root executed the probe. The response reported canonical
`__FILE__` and `DOCUMENT_ROOT` values.

## Fix and verification

`ad6fa84b` updates `stepanel-caddy-vhostctl` to use the isolated view as the
`php_fastcgi` root and explicitly sets `SCRIPT_FILENAME` and `DOCUMENT_ROOT`
to canonical site paths. Caddy keeps `ProtectHome=yes`; it does not gain
visibility into customer homes. Failure diagnostics now record the route,
view mount, and Caddy's mount namespace.

The updated helper was installed on the same disposable guest and applied to
the representative route. Caddy accepted the configuration. A live PHP probe
returned its canonical script and document-root paths. Local checks passed:

- `bash -n` for the changed shell helpers
- `scripts/test-caddy-legacy-permissions.sh`
- `scripts/test-capacity-profile-selinux.py` (7 tests)
- `deploy/lab/test_capacity_profile.py` (16 tests)
- `make release-check`

ShellCheck was not installed on the local runner. Exact-source hosted CI,
installed-host smoke, and a fresh capacity run are pending. The 25-site
profile has not yet completed, and no capacity measurement or operating
envelope is certified.
