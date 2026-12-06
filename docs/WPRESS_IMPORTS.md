# WordPress WPress imports

StePanel incorporates the standalone WPress Restore workflow from the sibling
`wpress_restore` project and adapts it to StePanel site roots and database
configuration.

## Host prerequisites

Install these commands on the destination host:

- `wpress-extract` from the WPress extractor package;
- WP-CLI (`wp`);
- `mariadb` or `mysql`.

Override executable paths with `STEPANEL_WPRESS_EXTRACT` and `STEPANEL_WPCLI`.
Production configurations must use absolute executable paths, and wp-cli must
be `/usr/local/bin/wp`. The root helper runs that fixed path as the site's
isolated account, so the imported site's PHP never executes with panel
privileges. The site is sealed to that account before the first wp-cli call.
Set `STEPANEL_ACCOUNT_KEY` before enabling imports: the database password is
held in an encrypted durable job payload and is never returned by job-status
APIs. Preserve this key with the control-plane database during recovery.
Use `/api/wpress/preflight` to verify availability.

## Restore procedure

1. Open the WordPress migration card in the administrator dashboard.
2. Select the `.wpress` backup and destination website. StePanel generates a
   fresh database name, database user, and password, then detects the imported
   table prefix after loading the database.
3. Review the destination and archive in the confirmation dialog. StePanel
   validates archive paths and expanded size before changing the website and
   keeps the existing site in its recovery transaction during replacement.
4. Optionally open Advanced settings to change the generated database names,
   password, destination URL, or table prefix.
5. Follow the durable migration job in Operations, then verify WordPress,
   permalinks, plugins, uploads, and database connectivity before switching
   public traffic.

The dependency panel explains which migration tool is unavailable and what
the hosting provider needs to repair. WP-CLI has a pinned installer at
`deploy/integrations/install-wp-cli.sh`; the WPress extractor currently needs
to be installed by the hosting provider from its supported package source.

The resulting names are prefixed with the site account, for example
`example_wordpress` and `example_wpuser`. The restore creates the database and
local database user through the restricted local helper (or the explicitly
configured remote administrative connection), imports `database.sql`, and uses WP-CLI for serialized-safe table
prefix and URL replacement.

When present, `package.json` metadata is applied after the database and files
are restored: the archived active plugin list, theme, and stylesheet are
updated through WP-CLI, and the base64-encoded `Server[".htaccess"]` payload is
decoded into the site's document root. Invalid metadata is rejected and the
site transaction is rolled back. Metadata reads are limited to 4 MiB before
JSON parsing and reject symlinked/non-regular files.

Uploads stream once into a private staged object; archive space and
`STEPANEL_MIN_FREE_BYTES` are admitted before the body is read. Before restore,
StePanel parses every fixed-size WPress header, rejects absolute/traversal and
duplicate output paths, checks record bounds and the 20 GiB expanded-tree cap,
then holds a durable cross-process capacity reservation for the declared
expanded size on both the import and site-staging filesystems. The extracted
tree is independently checked afterward. The reservation coordinates StePanel
operations but is not an OS-enforced quota on the extractor; host ENOSPC testing
remains required. API clients must send the `backup` file part after every
other form field.

Archives are extracted into a private staging directory. Symlinks are rejected,
the database dump is not copied into the public site, and a failed overwrite
attempt restores the previous site directory. WordPress code and plugins are
untrusted after extraction; scan and update them before placing the site on
public traffic.

On local installations, uploaded SQL runs as the new site database user and
therefore has privileges only on the new target schema. The root-only managed
database ledger supports cleanup of interrupted provisioning.
The database and user are also recorded in the site recovery transaction before
creation, so an unclean shutdown removes them before restoring the prior files.
