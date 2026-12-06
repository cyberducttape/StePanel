# StePanel Customer Workflows

This guide describes self-service workflows available to customers in the shared-hosting beta.

## The Customer Panel

Customers sign in at the panel address and land on `/panel`, a page of their
own (administrators keep the operator dashboard at `/`). Its sections are:

- **Home:** your plan, websites, and a live checklist for opening or creating
  a website, connecting a domain, and checking backup status. Unix usernames
  and folder paths are under **SFTP and account details** when you need them
  for file-transfer setup. If these details say **Not set up** after a website
  has been assigned, ask your hosting provider to enable SFTP file access for
  that website. A connected domain does not by itself prove that public DNS or
  HTTPS is working.
  If inventory or backup status cannot be loaded, Home reports that as an
  unavailable check rather than showing an empty result; use **Refresh status**
  to retry.
- **Websites:** add a website and open a website's workspace for domains,
  PHP, deployments, databases, backups, logs, workers, scheduled tasks,
  security and settings. The workspace keeps Overview, Guided workflow,
  Domains, and Backups in the main navigation; specialist controls are grouped
  under **Advanced administration**. Customers see plain-language website,
  data, domain, and backup checks in **Guided workflow**; administrators also
  see migration, service, and release diagnostics. Existing links to advanced
  sections open that group automatically.
- **Files:** the file manager described below.
- **Domains & SSL:** every connected domain, with a link to connect more.
- **Databases & backups** and **PHP, cron & logs:** shortcuts into each
  website's workspace.
- **Account:** plan and limits, team members, password, MFA and API tokens.
- **Activity:** recent operations and the account's audit trail.

`GET /api/account/hosting` returns the same account summary for scripts
(token scope `site:read`).

## First Sign-in and Account Security

Open the private, single-use activation link from your hosting provider and
choose a unique password between 20 and 72 UTF-8 bytes. The invitation link
expires after 72 hours. After activation, sign in at the panel address and
follow the prompt to set up your authenticator before managing websites.

If the panel asks you to secure your account, open **Account → Set up two-step
sign-in** and choose **Set up authenticator app**. Scan the QR code with an
authenticator app. If you cannot scan the QR code, enter the displayed setup
key in the app and keep that key private. Enter your current password and a
fresh six-digit code from the new authenticator, then choose **Verify and turn
on two-step sign-in**. The panel signs you out; sign in again with an
authenticator code.

If you already use an authenticator and want to switch apps, choose **Replace
authenticator app** instead. Confirm your password and a current code from your
existing app, then scan the new QR code and enter a fresh code from the new app.
The confirmation button says **Verify and replace authenticator app**. The
panel signs you out after the change.

Next, open **Manage sign-in recovery codes** and generate the 10 one-time
codes using your password and authenticator code. Save them in your password
manager before leaving the page; they are shown only once. Creating a new set
invalidates the previous set and signs out all sessions. Keep at least one
recovery code available in case you lose access to your authenticator.

## Hosting Account Layout

Like cPanel, a hosting account is one system user with a home directory. The
main website is served from `/home/USER/public_html`; each addon domain or
subdomain website is served from `/home/USER/DOMAIN`. PHP state for a website
lives in `/home/USER/.stepanel/sites/SITE`. Everything in the home belongs to
the account's system user, which is also the user an SFTP login, cron tasks
and PHP run as.

## Create a Site

If you are the account owner, open **Websites** and use the **Create a
website** form. Your first blank site can be created before you connect a
domain:

1. Enter a **Website address** if you have a domain. For a blank website, you
   can leave this empty and connect a domain later. For WordPress, enter the
   domain you plan to use; WordPress needs a public hostname.
2. Keep the suggested **Website name** or choose another one. Names use
   lowercase letters, numbers, dashes, or underscores. This name is for your
   hosting dashboard; it does not have to match the domain exactly.
3. Leave **Website type** on **Choose automatically (recommended)** unless
   your hosting provider asked you to select **Primary website**, **Additional
   domain**, or **Subdomain**.
4. Under **Starting point**, choose **Blank website** to upload your own files,
   or **WordPress** to have StePanel install WordPress. WordPress is available
   only when this hosting server has its required services; if it is
   unavailable, the form explains why and offers Blank website instead.
5. Choose **Create website** and follow the progress in the panel. The first
   blank website uses `public_html`; later websites get their own folder. A
   blank website does not connect a domain: upload your site files, then open
   its workspace and choose **Domains** to connect one. WordPress setup
   connects the hostname as part of provisioning. Each website runs in its
   own PHP-FPM pool under your hosting account.

Site creation runs as a durable job. If it fails, the worker attempts to remove
partial resources. Check **Operations** before retrying a failed creation; if
StePanel says recovery is required, contact your hosting provider.

Team members cannot create websites. Ask your account owner to create the
website or assign an existing website to your account.

When you choose WordPress, the form first asks you to prove domain ownership.
Add the supplied TXT record in the DNS settings for the company managing your
domain's nameservers, then return and choose **Check TXT record**. This record
does not change your current website, email, or nameservers. Save the
WordPress administrator password in your password manager; it cannot be shown
again after the site is created. For visitors to reach the new site, point its
DNS A record to the IPv4 address shown under **Domains & SSL**, when your
hosting provider has supplied it there; otherwise ask them for the address. Add
an AAAA record only if your provider gave you an IPv6 address for this server. Ports
80/443 must also be reachable. Caddy issues HTTPS certificates automatically
after the domain points here. On Apache or OpenLiteSpeed, ask your hosting
provider how certificates are issued for your account.

### Create a Site with the API

Use the API for scripts and deployment automation. A token needs the
`site:deploy` scope.

```bash
curl -X POST "https://panel.example.com/api/sites" \
  -H "Authorization: Bearer YOUR_API_TOKEN" \
  -H "Idempotency-Key: create-mysite" \
  -H "Content-Type: application/json" \
  -d '{"site": "mysite", "template": "php"}'
```

Add `"kind": "addon"` (or `"subdomain"`) and `"domain": "shop.example.org"`
to create a website in its own folder; `"kind": "main"` asks for
`public_html` explicitly. Without a kind, the first website is the main one
and later ones are addon domains.

The response is `202 Accepted` with a `job_id` and a `status_url` to follow.

- Only the account **owner** of an active (not suspended) account can create
  sites; members with other roles receive `403`.
- A request that would exceed the plan's site limit, or uses a name that is
  already taken, receives `409`.
- Creating a blank PHP site does not publish a domain. Open that website’s
  **Domains** tab, add the domain, and follow the TXT ownership check before
  pointing its A/AAAA record to this server. WordPress connects its hostname
  during setup after domain ownership verification.

The WordPress option provisions the application, site-owned database and
PHP-FPM pool, HTTPS configuration, security defaults, and scheduled backups.
Follow the job to completion and verify the resulting site before sharing its
URL. Node site creation is not available yet. Existing sites can use the
tenant-scoped Git deployment workflow described in
[Git deployments](GIT_DEPLOYMENTS.md); the repository and ref are validated,
the deployment runs as a durable job, and the site must have a configured
deploy key or use a public repository allowed by the host policy.

## Manage a Database

Open the website workspace and choose **Databases**. To create one, choose
**Create a database**, enter a name and username, then generate a password or
enter one that meets the form's rules. Save the password in your password
manager before leaving the page. StePanel shows the database type, name, user,
and host with the password; use those values in your application's database
settings. The password is not shown again after you leave the page.

To change a database password, use **Rotate credentials** next to that
database. Generate and copy the new password before submitting, then update
your application's saved database settings right away. Until the application
uses the new password, it cannot connect to the database. StePanel does not
change the application's settings for you.

To remove a database, choose **Delete** and review the impact summary. Confirm
by typing the requested phrase. StePanel creates and verifies a safety backup
before deleting the database and its managed user. Keep a separate backup if
you need the data for longer-term storage.

## Manage Files

Open **Files**, choose the website you want to update, then upload or manage
files in its **Website root** folder. This is the folder visitors see when
they open the site. Use the breadcrumbs above the file list to move through
folders and return to the root.

- Choose **Upload files** to publish files from your device. Uploads up to
  100 MiB are supported and can resume if your browser connection is
  interrupted.
  If an uploaded name already exists, the panel asks before replacing the
  live file. If the folder listing is incomplete or unavailable, it warns that
  a hidden file could have the same name. Cancel and check the folder over
  SFTP if you are unsure.
- Click a text file to edit it in the panel. Edits are limited to 4 MiB; choose
  **Save** to update the live file. If someone else changed it while you were
  editing, choose **Reload latest** to review their copy before saving.
- On Caddy hosting, images, stylesheets, scripts, and fonts may stay cached for
  up to one hour after an update. To publish a static file change immediately,
  use a new filename and update your page to use it. If you need to keep the
  same filename, open that website's **Overview** and choose **Clear this
  website's cache**. This clears cached files for that website's connected
  domains only. If the control is unavailable, connect a domain or ask your
  account owner or hosting provider for help.
- Choose **Download** to save a file to your device. Use **Rename** to change
  a file or folder name.
- **Delete** removes the selected item immediately. Deleting a folder also
  removes everything inside it. Take a backup first if you may need those
  files later.
- The panel records file changes in **Activity**. It prevents access to files
  outside the selected website's root folder.

For files larger than 100 MiB, use SFTP. The Files page shows the hosting
account's SFTP username and the selected website's folder, and links directly
to that website's **Security** page for SFTP access and key settings. Ask the
hosting provider for the SFTP hostname and port. Keep the private key on your
device and never send it to the panel or another person. If you choose a file
above the browser upload limit, StePanel opens these SFTP instructions
automatically.

API tokens need `files:read` to list, read and download, and `files:write`
to change files. Viewers can read files; developers can also change them.
The endpoints are listed under `/api/sites/files/` in the
[OpenAPI contract](openapi.yaml).

## Run a Scheduled Task

An account owner, manager, or developer can add a scheduled task. Most websites
do not need one. Add a task only when your website software tells you to run a
command on a schedule, for example Laravel's
`php artisan schedule:run`. If you are unsure which command to use, ask your
developer or hosting provider before adding one; StePanel cannot determine
what a custom command does.

Open **Websites**, choose the site, then open **PHP, scheduled tasks & logs**
and select **Tasks**. Enter a name you will recognize, the command from your
website software, and when it should run. Choose hourly, daily, weekly, or
monthly. Times use the server's time zone. The command runs from the website's
main folder under that website's isolated account. It does not run as the
server administrator.

The task starts enabled. Use **History** to see whether it ran successfully,
and **Delete** to remove a task you no longer need. A task can change your
website or data, so check the command with your developer before saving it.

## Deploy from Git

An account owner, manager, or API token with `deploy:write` can deploy an
assigned site from Git. The operation is queued and returns a job ID, so a
browser disconnect does not cancel the deployment.

```bash
curl -X POST "https://panel.example.com/api/sites/git-deploy" \
  -H "Authorization: Bearer YOUR_API_TOKEN" \
  -H "X-CSRF-Token: YOUR_CSRF_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"site":"mysite","repository":"https://github.com/example/mysite.git","ref":"main"}'
```

Follow the returned `status_url`. Git deployment replaces the site files but
does not migrate databases or run repository-provided build scripts. Use the
release-pipeline workflow when a separately allowlisted, sandboxed build is
required.

## Test and Restore Backups

Use a test restore to check a backup without changing your live website.

### Use the Backups tab

1. Open **Websites**, choose your site, and open **Backups**.
2. To test that a backup can be restored, choose **Test this backup**. This
   starts a restore rehearsal; your live website is not changed. Follow its
   progress in **Activity**.
3. To browse a separate copy, choose **Preview files on a test site** or
   **Preview site + database on a test site**. Enter a test domain that already
   points to this server. For a database preview, select the dump and enter a
   new database name, user, and password. The test restore uses separate site
   files and, when selected, a separate database.
4. Confirm the action and follow the job in **Activity**. Wait until it
   completes before opening the test domain. The live website is left alone.
5. Check pages, sign-in, forms, and database-backed content on the test site.

The backup preview is for inspection and is not linked to the guarded
promotion workflow. If you need to put backup files or database contents back
on your live site, contact your hosting provider; deployments publish
application code and do not restore the database.

### Clone WordPress and promote a tested copy

For WordPress sites, **Backups → Advanced staging tools → Clone WordPress to a
test site** makes a separate copy of the current site, including its database.
The panel asks for a test site name, domain, database credentials, and Basic
Auth credentials. The staging copy is protected with Basic Auth and noindex.

After checking the copy, choose **Promote a test site to production** in
**Advanced staging tools**. Enter the staging site name, review the promotion
preview and recovery plan, and confirm the exact phrase shown by the panel.
Promotion creates a safety backup before cutover and retains the previous
production database. Check the resulting job and test the live website before
removing either recovery copy. Staging cleanup is still handled by your
hosting provider.

### API workflow (automation)

Use the API steps below from scripts. For ordinary browser use, follow the
Backups tab instructions above.

#### 1. Identify Your Backup

List available backups for your site:

```bash
curl -X GET "https://panel.example.com/api/backups?site=mysite" \
  -H "Authorization: Bearer YOUR_API_TOKEN"
```

Response includes backup names like `20260919-143022.000000000-mysite`.

#### 2. Start a Restore-to-Staging Operation

Create a staging restore by POSTing a restore request:

```bash
curl -X POST "https://panel.example.com/api/backups/restore-to-staging" \
  -H "Authorization: Bearer YOUR_API_TOKEN" \
  -H "X-CSRF-Token: YOUR_CSRF_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "backup": "20260919-143022.000000000-mysite",
    "site": "mysite",
    "domain": "staging.example.com"
  }'
```

**Required fields:**
- `backup` — The backup name (from the list above)
- `site` — Your site name (must be assigned to your account)
- `domain` — The domain to serve the staging site from (must point to the same server)

**Optional fields for database restore:**
- `database` — Source database name in the backup
- `target_database` — New database name to create (e.g., `mysite_staging`)
- `target_user` — New database user to create
- `target_password` — Password for the new user

#### 3. Follow the Restore Job

The request returns `202 Accepted` with a `job_id` and `status_url`; this means
the restore was queued, not that it has finished. Follow the job in **Activity**
or request the exact `status_url` returned by the API:

```bash
curl "https://panel.example.com${STATUS_URL}" \
  -H "Authorization: Bearer YOUR_API_TOKEN"
```

Set `STATUS_URL` to the response's `status_url` value. Wait for the job's
`state` to become `completed` before visiting the staging domain. If it becomes
`failed`, read the job's `error` and resolve that issue before retrying. The
staging route is activated only after the restore finishes successfully.

#### 4. Test Your Site

1. Point your test domain to the staging site
2. Visit `https://staging.example.com` and verify:
   - All pages load correctly
   - Database queries work
   - Forms submit successfully
   - Search functions work
   - Third-party integrations function
   - Cron jobs and background tasks execute

If you notice any issues, leave production unchanged and contact an administrator to remove the staging route or investigate the backup.

#### 5. Finish the Test

This API restore creates a test copy and leaves production unchanged. It does
not create the WordPress clone relationship used by the guarded promotion
workflow above. Do not copy the test files or database over production by hand.
If you need to publish changes from this restore, ask your hosting provider to
review the result and plan the production update. Contact them to remove a test
site when you no longer need it.

### Best Practices

1. **Always test on staging first** — Never restore directly to production without testing
2. **Test with production data** — Use realistic data volumes and content to catch performance issues
3. **Document what you test** — Keep a checklist of critical features to verify after each restore
4. **Keep backups recent** — Schedule regular automated backups so staging tests use current data
5. **Monitor error logs** — Check application logs for errors that might not be visible in the UI

### Restore Verification Checklist

After a restore-to-staging operation, verify:

- [ ] Homepage loads without errors
- [ ] All pages accessible (navigation, menus work)
- [ ] Database connectivity confirmed
- [ ] Search functionality works
- [ ] Forms can be submitted
- [ ] File uploads work
- [ ] Images and assets load
- [ ] Third-party APIs/integrations function
- [ ] Admin/backend interfaces work
- [ ] Application performance is acceptable
- [ ] Error logs show no critical issues

### Common Issues and Solutions

**Q: "Staging destination already exists" error**
- A staging destination from a previous restore still exists
- Ask an administrator to clean up the previous staging route before retrying

**Q: "Backup verification failed" error**
- The backup archive may be corrupted
- Contact support if backups consistently fail verification

**Q: Database restore fails**
- Verify the source database name exists in the backup
- Ensure target database credentials meet system requirements
- Check for SQL mode compatibility warnings

**Q: Staging site loads slowly**
- Large restores may take time to extract files
- Monitor job status and wait for completion
- Check server disk space (20GB+ recommended for large backups)

## Rate Limiting and API Quotas

API requests are rate-limited to prevent abuse:

- **Authenticated endpoints**: 100 requests per minute
- **Restore operations**: Limited to 1 concurrent restore per site
- **Backup list**: 1000 results maximum

If you hit rate limits, wait a few seconds and retry.

## Support and Escalation

If something does not work, open **Activity** and check whether the operation
is still running or has finished. For a failed setup, backup, restore, or
deployment, follow the details shown there before trying the same operation
again. If StePanel says recovery is required, stop and contact your hosting
provider.

If your hosting provider has configured support details, use the **Support
center** or **Email support** link at the bottom of the panel. If neither link
is shown, use the support channel from your hosting signup or welcome message.

When you contact support, include your website name, what you were trying to
do, when it happened (including your time zone), and the exact error message
or a screenshot. For an operation listed in **Activity**, include its job ID.
For a domain problem, include the domain name and the company where its DNS is
managed. Your hosting provider can tell you which additional details they need.

Never send your password, authenticator code, recovery codes, API token,
private SSH key, or database password in a support message or screenshot.

## Backup and Restore Assurance

Before relying on any backup, you should verify it actually restores. StePanel automatically verifies every backup:

```bash
curl -X GET "https://panel.example.com/api/backups?site=mysite" \
  -H "Authorization: Bearer YOUR_API_TOKEN"
```

Each backup result includes:

- `verified_at` — When the backup was last verified
- `archive_verified` — Whether the archive archive integrity is confirmed
- `database_dump_verified` — Whether database dumps are readable
- `manifest_signed` — Whether the backup manifest is cryptographically signed

A backup is only safe to rely on if `archive_verified` is `true` and `verified_at` is recent (within 7 days).

## Next Steps

- [Set up automated backups](OPERATIONS.md#backup-scheduling)
- [Monitor backup status](OPERATIONS.md#backup-verification)
- [Configure offsite backup retention](INTEGRATIONS.md#offsite-backup)
