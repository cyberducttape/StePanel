# HTTPS certificates

How certificates are issued depends on the host's web server.

## Caddy (default)

Caddy obtains and renews certificates itself for every domain that StePanel
publishes. There is nothing to install or start, and
`POST /api/certificates/issue` answers `409`.

For a certificate to be issued:

- The domain's DNS must point to this server.
- Ports 80 and 443 must be reachable from the internet.

A route can go live before its certificate exists. StePanel waits about 15
seconds for new certificates. After that it keeps the route, and the helper
prints the domains that are still pending. Caddy keeps trying in the background,
and visitors see a certificate error until it succeeds. The panel does not yet
list pending certificates, so check the domain in a browser, or:

```sh
sudo journalctl -u caddy --since '1 hour ago' | grep -i certificate
```

Any other failure while publishing rolls the routes back.

## Apache

On Apache, StePanel can install Certbot and request Let's Encrypt certificates.
Enable this during installation:

```sh
sudo STEPANEL_INSTALL_TLS=1 \
  STEPANEL_WEBSERVER=apache \
  STEPANEL_ADMIN_PASSWORD='use-a-secret-manager' \
  STEPANEL_PANEL_HOSTNAME=panel.example.com ./install.sh
```

The installer adds `certbot` and its Apache plugin, installs the root-owned
`stepanel-certbot` helper, and enables Certbot's renewal timer.

Before requesting a certificate:

- Point the domain's DNS record at the server.
- Make ports 80 and 443 reachable from the internet.
- Make sure Apache has a matching virtual host and no conflicting proxy.
- Use a specific hostname. Wildcard certificates are not supported.

Request the panel's own certificate on the host before the first login:

```sh
sudo stepanel-certbot panel.example.com admin@example.com
```

For site domains, an administrator uses two requests:

1. `POST /api/certificates/preview` with `domain` and `email` describes the
   change and returns a token.
2. `POST /api/certificates/issue` with the same values and that `preview_token`
   queues a durable job. The token expires after five minutes, and is refused if
   the certificate changed in the meantime.

Follow the job at `/api/jobs/JOB_ID`. Requests for one domain run one at a time
and are recorded in the audit log. The root broker runs the fixed helper, so
there is no separate sudo rule for Certbot. The helper also redirects HTTP to
HTTPS.

Certbot's timer renews certificates. Check its logs, and check Apache after a
renewal.
