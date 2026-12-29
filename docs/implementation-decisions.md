# WP Maintainer implementation decisions

## Application foundation

WP Maintainer is a single-host Go application backed by SQLite. The primary process serves the dark dashboard and API, schedules runs, and owns durable workflow state. Use server-rendered HTML, locally compiled Tailwind, and authenticated WebSockets. Keep domain and authorization logic independent of the HTTP transport and templates.

Use SQLite WAL, foreign keys on every connection, versioned migrations, short write transactions, and transactional claims. Persist the run snapshot, attempts, events, and site and workspace ownership independently of the worker process. A human gate releases the worker slot while retaining site ownership. Unknown external operation outcomes require reconciliation before advancement. Store artifacts on disk and scope every artifact read to the applicable sites. Store encrypted secrets separately from run snapshots, under an external key, and reference immutable secret versions.

The primary process owns no container runtime socket. A separate authenticated broker provides typed operations for disposable workloads. Restrict image digests, command arguments, mount roots, network access, and resources per operation. Give child workloads access only to their approved run inputs and output paths. Reconcile abandoned workloads on restart.

The module requires the Go version specified in go.mod and pins **mattn/go-sqlite3 v1.14.53** for SQLite (CGO, matching PodNest). The SQLite driver was released November 5, 2026. **golang.org/x/crypto v0.59.0**, released November 11, 2026, provides Argon2id. WebSocket, SSH/SFTP, Tailwind, and execution image dependencies are deferred until their implementation milestones.

## Maintenance boundaries

A site represents a single WordPress install or an entire Multisite network. Sync only the managed WordPress distribution paths and reject path traversal, symlinks, and overlapping workspaces. Preserve staging configuration, uploads, and other site-owned paths. Export the complete production database only when due and import solely into verified local staging. Treat dumps as temporary and verify staging isolation before running PHP.

Preflight precedes mutations. Promotion requires the required security, visual, health, and approval evidence for the actual revision being promoted. Pushes to a production baseline can trigger live deployment. Keep baseline pushes disabled for a site until the operator verifies how its deployment automation reacts to that ref. Rollback is code-only and requires explicit confirmation.

## Verified integration contracts

### Visual Regressor

The supplied archive includes maintenance API documentation and route implementations for scoped project listing, run submission, polling, paginated results, and PDF download. The adapter will validate the saved production and staging URLs against the site, use a scoped HTTPS bearer token, and persist the idempotency key before submitting. It will assess verdict and coverage separately and retrieve results before external retention expires. The existing PDF route can be unavailable under trial licensing. Archive inspection confirms the code is present. Deployment, migration, token provisioning, and live access are unverified.

### WP Malware Scanner

The local scanner checkout matches the public main branch at **0b8236e224899ebb35995f0f40a631d2750813bf**. That revision emits JSON schema version 1 with separate execution and finding status, structured check outcomes, skipped and excluded scope, and open findings. It returns exit 2 for incomplete required coverage or report failures. Exit 0 can coexist with informational findings or optional coverage limitations. Validate fresh JSON from a dedicated per-run output directory, reconcile it with process status, and require the configured coverage before progressing. Run with AI off unless permitted by the site's settings. Confirm the published image digest and current mount and resource requirements when implementing the broker adapter.

## Initialize a database

On Linux, build with CGO enabled and a C compiler available. Run the initializer from the repository root with an application-owned path.

```sh
go run ./cmd/wp-maintainer -data-dir ./data init-db
```

The command creates a missing data directory with mode 0700 and a database with mode 0600. For an existing directory or mounted volume, configure owner-only access before starting. Re-running the command applies only pending migrations.

## First-run setup

Open the loopback preview and set a password for the built-in admin account. The initial administrator can use only the password on loopback HTTP before TOTP enrollment. The setup page includes an authenticator key and recovery codes for subsequent HTTPS use. HTTPS requires a verification code, and verified accounts require one even on loopback. WP Maintainer manages its encryption material in the private state volume. Keep that volume intact across restarts.

For a new installation that will be accessed only through a reverse proxy, bootstrap from the host console before opening the service. The public proxy does not expose first-run setup.

```sh
go run ./cmd/wp-maintainer -data-dir ./data bootstrap-admin admin < /path/to/private-password
```

Existing installations that use an externally managed vault key can continue to pass their original -key-file override.

## Serve the account interface

For a local preview, start the application and open http://localhost:8443. The native default listens on loopback and needs no TLS certificate.

```sh
go run ./cmd/wp-maintainer -data-dir ./data serve
```

For a public HTTPS origin, terminate TLS at your reverse proxy. The application uses HTTP on the backend and requires the direct peer to match the configured proxy IP. Bind the backend to a private interface or loopback. Set the public origin to the exact URL used in the browser.

```sh
go run ./cmd/wp-maintainer -data-dir ./data \
  -origin https://maintainer.example -trusted-proxy 127.0.0.1 serve
```

In the proxy's HTTPS configuration, preserve the original Host and overwrite the forwarded scheme and client IP. An nginx location can use these directives.

```nginx
proxy_pass http://127.0.0.1:8443;
proxy_set_header Host $http_host;
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header X-Real-IP $remote_addr;
```

In a container deployment, set the listen address to the container interface and use the proxy IP observed by the application. Restrict backend access to the proxy network. Override the example's command to use -origin and -trusted-proxy without the TLS certificate flags.

Direct HTTPS is also available by setting an HTTPS origin and passing -tls-cert and -tls-key. Direct connections ignore forwarded headers.

## Run the primary container

On a Linux container engine with host networking support, build and start the local preview in one command.

```sh
docker compose -f docker-compose.example.yaml up --build -d
```

Open http://localhost:8443 and set the admin password. The example uses host networking to keep its HTTP listener on loopback. It runs as UID and GID 65532 with a read-only root filesystem, and it keeps application state in the named volume mounted at /data. On Docker Desktop, host networking must be available and enabled for this example.

For staging inspection, add a read-only bind mount of your dedicated staging directory at /sites. For a reverse proxy deployment, configure the private backend and trusted proxy as shown above.

## Register a staging workspace

Open a site's **Settings** page as an administrator or assigned manager. Use the container-visible path under /sites, or configure a different root for a native service with -sites-root. The current validator expects a standalone Git checkout with a .git directory and a standard WordPress directory layout. Linked Git worktrees require shared Git directory validation before they can be registered.

Save the production, local staging, and public staging URLs and the Git names. Settings are versioned, overlapping workspaces are rejected, and active runs retain the saved revision they were booked with. Connectivity checks and permission to mutate a workspace belong to preflight and the execution broker.

## Set a maintenance calendar

Set a client schedule from the sites page. A site can inherit that rule, use its own rule, or turn scheduling off. Rules support daily, weekly, and monthly intervals in an IANA time zone. Weekly and monthly rules use the anchor weekday or day of month. A monthly rule skips months without that date.

For a repeated local time, choose the earlier instant. For a missing local time, use the next valid minute that day. Skip a civil date that was removed entirely. After downtime, select only the latest due local date after the site's latest booked schedule date. An active job keeps its existing reservation. The scheduling panel shows the next five occurrences with their original local dates and resolved UTC times. Site previews also show which due times fall inside a global, client, or site blackout. **Calendar** shows booked occurrences for accessible sites in list, week, and month views. Managers and administrators also see future dates from active site schedules, displayed separately until booked. Upcoming dates show whether the resolved due time is covered by a blackout. Filter by client, site, and scheduled date. Select a day to see its booked runs, and open individual run history from manager and administrator views. With an execution broker configured, set `WPM_SCHEDULED_PREFLIGHT=1` on the primary application to book read-only maintenance preflight checks from saved schedules. They appear in site history with the scheduled date and use the existing blackout and worker admission rules. They do not prepare packages or publish Git branches.
Set `WPM_SCHEDULED_REVIEW=1` to use the review preparation plan for scheduled occurrences. This mode takes precedence over scheduled preflight when both settings are enabled. Sites need a registered snapshot, review prefix, artifact storage, at least one registered update package, and the pinned Git and malware scanner images in the broker's local Podman storage. The scheduler leaves unconfigured occurrences unbooked. Site managers can see the current unbooked occurrence under **Scheduling** when broker setup is incomplete or the planning request failed. Changed bundles still require a manager’s explicit approval before branch publication.
Use **Pause run** to stop at the next safe stage boundary. **Resume run** releases an operator pause. Review approvals and uncertain external operations still use their dedicated controls.
Assigned read-only users can view maintenance status and the current stage from the site page.
The Sites dashboard lists pending approvals, reconciliations, release handoffs, completion reports, and audits for completed no-change reviews within the signed-in manager’s assignments. A failed scheduled occurrence stays visible until the site books a newer scheduled occurrence. On an assigned reader’s site page, the state and current stage refresh while the page is visible. Every refresh checks the reader’s current site access.
Open **Run event history** on a site run to see its stage transitions and operator actions. Site managers and administrators can view events within their site scope and download the current page as JSON.
Administrators can open **Audit history** from Accounts to see account, configuration, and retention actions recorded in the administrator audit trail.

## Check Git through the execution broker

Run the broker under a dedicated non-root account in the Linux environment that owns Podman and the staging paths. Use a cgroup v2 system that enforces rootless memory, CPU, and process limits. Pre-pull the pinned image as that account. Jobs never pull images during execution.

```sh
podman pull docker.io/alpine/git:v2.54.1@sha256:27279f417b0d0f6267fe22468fb12ecc2dd84783e6b44a6642d1c31f61e174b7
go build -o wp-maintainer-broker ./cmd/wp-maintainer-broker
./wp-maintainer-broker -socket /path/to/private/run/broker.sock \
  -registry /path/to/site-allowlist.json -token-file /path/to/broker-token
```

The allowlist is a host-managed JSON array with a numeric id, the application_path shown in site settings, and the canonical host_path seen by Podman. Use one entry per standalone checkout. The broker account must own the socket directory. Give the application access to the socket through a dedicated group and a read-only directory mount, and make the same private 32-byte token readable by both services through separate protected paths. Protect the checkout's ancestors from tenant writes. Pass -broker-socket and -broker-token to the primary process.

Open the configured site's **Check Git checkout** action. It reports the local working tree and cached tracking divergence. The isolated operation has no network, mount writes, or Git remote credentials. Queued staging inspections can also verify the production and staging branch heads advertised by a Git smart HTTPS endpoint. To enable this for a site, add a remote to its broker registry entry and restart the broker.

~~~json
{
  "id": 1,
  "application_path": "/sites/stage",
  "host_path": "/srv/maintainer/stage",
  "remote": {
    "url": "https://git.example.org/team/site.git",
    "address": "192.0.2.10",
    "username": "maintainer-readonly",
    "token_file": "/run/wp-maintainer/git-read-token"
  }
}
~~~

Replace the example address with the approved endpoint's IP. The checkout's configured Git remote must match the registered repository URL. The broker connects to the pinned address, validates TLS for the URL hostname, and rejects redirects. For a public repository, omit username and token_file. For a private repository, use a regular file with mode 0600 owned by root or the broker account and a repository-scoped read-only token. The isolated Git workload reads the checkout configuration without the token.

The inspection displays the advertised commits and marks missing branches or failed verification as unsuccessful while retaining the local checkout result. Sites without a remote registration still receive local inspection results. Checkout readiness flags pending changes, detached or unborn HEAD, an unexpected staging branch, missing or unverified remote heads, and a local commit that differs from public staging. The inspection also checks for the dated updates branch and conflicting parent or child branch names locally and in the remote advertisement. Its name uses the saved updates prefix and the date the inspection was queued in UTC, in MMDDYYYY format. This is an observation for the inspection date. A maintenance run will need to check its own branch immediately before creating it. Branch discovery makes a read-only request for refs. The broker compares the advertised staging commit against the inspected local commit using the checkout’s existing Git objects. A shallow checkout or missing objects leave the relationship unknown for differing commits. Fetching objects and Docker-based broker execution remain pending.

## Compare a production snapshot

The broker registry can also specify a site’s source_path. Point it to a host-managed, read-only WordPress snapshot with protected ancestors, outside all registered staging workspaces. Restart the broker after updating its registry. Staging inspections compare the snapshot to the checkout and report how many managed paths would be added, updated, removed, or replaced. A saved preview lists up to 50 changed paths from the comparison, with an additional path-size budget. Counts cover the entire comparison. Site managers can download a JSON list of all changed paths from the saved inspection when the report fits within 4 MiB. New downloads use schema version 2 with the WordPress core versions observed during the comparison and a changes array. Earlier saved downloads retain their original array format. New reports record the staging fingerprint in before and the production snapshot fingerprint in after. A missing side is omitted. Regular files include their size in bytes and SHA-256 hash. Directories include their type. Unmanaged paths are excluded. The comparison reads up to 100,000 directory entries and hashes up to 2 GiB across both trees within a 30-second budget. Maintenance preflight fails if a configured comparison cannot complete.

## Preview a production sync commit

The broker can create a disposable, network-disabled checkout from an explicit local Git commit and overlay the registered production snapshot’s managed files. It verifies the actual staged Git paths, creates a temporary commit, and returns the changed-file count. The checkout and commit are discarded afterward in preview mode. To prepare a durable artifact, run the broker with -sync-artifacts pointing to a broker-owned directory with mode 0700 outside all source and staging trees. Preparations with a stable request key atomically publish a private Git bundle and manifest. Retrying the same request returns the original result. The worker’s prepare_production_sync stage uses the production commit from the same run’s successful preflight. It stores the request key before calling the broker and records the bundle receipt before advancing. The bundle requires that pinned base commit. Site managers can select Prepare sync bundles under Run checks to run preflight, production preparation, and staging preparation together. The saved result and comparison report appear in site history. The registered checkout, its Git refs, and the snapshot receive no writes.

## Prepare the staging commit

The broker can apply a saved production bundle to the pinned staging base in a disposable checkout. It saves the result as an incremental staging bundle and reports conflicts before a bundle is published. The staging bundle requires the pinned staging base and preserves unrelated staging files. The worker records the staging bundle receipt or the conflict, and site history shows both preparation results. Prepare and scan staging queues an additional filesystem malware scan against a fresh checkout of the exact prepared staging commit. An incomplete scan preserves the bundle preparation results and fails the check. After a completed run with staging changes, a site manager can download the incremental Git bundle from that entry. Importing it requires the staging base recorded in the bundle.

## Publish a review branch

Review publishing is opt-in through the broker remote’s review_prefix and publish_token_file settings. Use a dedicated write credential and a prefix that does not deploy anything. For a private certificate authority, set the remote’s optional ca_file to the canonical path of its PEM bundle. The broker and the isolated Git job both verify the HTTPS hostname against that CA. The broker checks the saved assembled bundle, verifies the approved repository and original staging head, then creates a dated branch in the configured prefix. Its create-only lease never replaces an existing ref. The broker confirms the final remote head before reporting success. Site managers can select Prepare for review branch. The run scans the prepared staging baseline before applying packages, then scans the updated bundle. Both scans must pass. New scan results record the prepared commit in site history, and review publication verifies that the post-update scan covered the commit it will publish. Existing scan results retain their recorded coverage. The run pauses after assembling its update bundle when there are net changes. A verified no-change bundle completes without requesting approval or publishing a branch. A manager can download it to review, and the broker checks the exact saved receipt again before approval releases publishing. If publication loses its receipt, Verify review branch checks the remote ref without writing to it. The worker records success only when the branch points to the approved commit.
After a manual promotion, select **Check public staging Git branch** on the completed review run. The broker reads the remote branch and site history records the observed head and time. An exact match confirms the Git ref. Merge or squash commits have different IDs, and this check does not verify the running deployment.
To check the running public staging deployment, enable `report_revision` in its registered HTTPS health endpoint. Configure the deployment to send one `X-WP-Maintainer-Revision` header containing the full Git object ID of the code actually served on a successful response. Serve the header from the deployed release and disable intermediary caching for the endpoint. **Check public staging deployment** records the HTTP result and reported revision separately from the Git observation.
Once both observations match the published commit, an assigned manager or administrator can select **Approve public staging** after reviewing the site. Approval rechecks the Git ref and deployed revision, then saves the operator, commit, and time. It does not trigger production deployment.
Use **Run review visual check** to attach Visual Regressor evidence to the published commit. The staging HTTPS endpoint must report the same revision before the provider starts and again before a passing result is saved. Once attached, the latest visual check must pass before staging approval. Set `WPM_REQUIRE_REVIEW_VISUAL=1` to require this evidence for all new review runs. Booking requires a configured Visual Regressor provider and a matching public staging HTTPS endpoint registered with revision reporting. The requirement is saved with the run.
After staging approval, **Confirm production pull request refs** checks that the public staging HTTPS endpoint still reports the approved commit. It then checks that the review and public staging branches still point to that commit and the production branch still points to its saved preflight base. Site history records the verified source and target for a manual pull request. The pull request draft supplies a copyable title and description with the saved branches and commit IDs. Administrators can edit the default text under **Production pull request draft defaults** on Accounts. A client can use a saved copy with its own wording. **Use global draft** removes the client override and restores inheritance. The editor’s sample preview shows how placeholders expand before saving. The handoff replaces them with site and handoff values as plain text. For verified GitHub.com, GitLab.com, and Bitbucket Cloud repositories, the handoff also links to the host’s manual request flow with the saved branch names. This check creates no pull request and changes no Git refs.
After opening the request, operators can save its number on the handoff. GitHub.com, GitLab.com, and Bitbucket Cloud handoffs link to the recorded number. The number is operator-supplied and does not affect release verification. For an older handoff without a saved repository link, **Refresh production request link** repeats the ref and staging deployment checks before saving a supported link.
After merging and deploying the pull request, use **Verify production release**. The broker reads the production ref and checks that it descends from both the previous production base and the approved review commit. Managed WordPress files must match the review commit. The registered Git checkout needs the relevant objects and enough history for these checks. Squash and rebase merges cannot preserve the approved commit as an ancestor. Enable `report_revision` on the production HTTPS health endpoint so its successful response can confirm the production ref is running. Verification rereads the production ref after the HTTPS check and records the release only if the ref still matches.

## Roll back production code

On the verified production release, confirm **Approve production code rollback**. Approval checks that the production branch still points to the exact verified release. A production health failure does not prevent approval.

Create a branch from the verified release commit and restore only the managed WordPress files from the previous production commit shown in the handoff. Review the diff in a pull request targeting the existing production branch. If the target branch has advanced, reassess the rollback before merging. Use the regular production merge and deployment process. The rollback has no database operation.

After deployment, select **Verify production code rollback**. The broker checkout needs the previous production commit, the released commit, and the new production commit. The app checks that production descends from the two saved commits, that managed files match the previous production commit, and that all other tracked files match the released commit. It requires a successful production HTTPS response reporting the new commit and rechecks the Git branch afterward. Site history keeps the original release and records the rollback approval and verification.

## Recover a maintenance run

Open the affected site and find the run in **Staging inspection** or its history. Use **Refresh status** while a run is pausing or cancelling. Check the recorded stage, pause reason, and run events before acting.

- **Paused by an operator**. Use **Resume run** when the site is ready. A run held by a blackout waits for the blackout to end.
- **Awaiting approval**. Review the saved update bundle before selecting **Approve review branch**. If verification rejects the bundle, review the saved results before starting fresh preparation.
- **Awaiting reconciliation**. Use **Verify review branch** for an interrupted publication. If the ref fails verification, check the remote branch in the Git provider before taking further action. For a visual check with a saved receipt, use **Resume visual polling**. If the visual booking has no saved receipt and its identity cannot be confirmed, **Abandon visual check** ends the local run.
- **Failed with a staging conflict**. Review the saved staging result and resolve the conflict in the site's normal Git workflow. Start a new preparation after the staging base is ready.
- **Scheduled review unbooked**. Open the occurrence under **Scheduling** or the shared calendar. Correct the saved setup issue. The scheduler reevaluates due occurrences each minute and clears the issue when it books the review.
- **Package preparation failed**. Compare the failed stage and its pinned versions with the broker registry. If the run reports a missing archive, restore the package at the path in the broker registry and verify that its checksum matches the pinned checksum. Correct any checksum, release declaration, or installed entry mismatch before starting a fresh preparation.
- **Pinned execution image missing**. Use the pinned Git or malware scanner pull command in this guide as the broker's rootless Podman account. A due scheduled review is reevaluated automatically. If an already booked run failed, queue a fresh run after the image is available.
- **Public staging approval or handoff blocked**. Use **Check public staging Git branch** and **Check public staging deployment** to compare the branch and the running release with the published review. For a blocked handoff, check the latest event to distinguish a review branch problem from a production branch that is missing or has moved since preflight.
- **Production verification blocked**. Check the latest reason on the Sites dashboard and review the saved evidence in site history. Correct the Git or deployment issue before selecting **Verify production release** again.
- **Failed or cancelled**. Use the saved observations to see where the run ended. Before starting another run, check the current Git and deployment state if a previous step could have changed either. Cancelling a run stops local execution at a safe boundary. It does not roll back a published branch or deployment, and remote visual checks may still finish.

## Check the WP-CLI runtime

A site registry entry can specify `wp_cli_image` as a locally available Podman image pinned by a SHA-256 digest. The image must provide a `wp` executable on its PATH. The authenticated broker endpoint `POST /v1/wordpress/cli-ready` accepts the usual `site_id` and application `path`. It reports `not_configured`, `image_missing`, or `ready` with the CLI version. A runtime or output error returns HTTP 502.

The check runs `wp --skip-packages cli version` and `wp --skip-packages cli cmd-dump` in isolated containers with networking disabled and no site mounts. Readiness requires the core update check and plugin and theme list commands. Staging inspection records the version or the failure if the registered image cannot run. Update discovery and database readiness require separate checks.

## Verify a staging database identity

The broker can verify the WordPress `home` and `siteurl` values over a local MySQL or MariaDB Unix socket. In the broker site registry, set `staging_database` with `socket`, `name`, `user`, `password_file`, `table_prefix`, `home_url`, and `site_url`. Use a staging-only SQL account with read access to the options table, a private password file, and the site's pinned `wp_cli_image` with PHP CLI and the mysqli extension. Keep the socket and password paths under protected host directories outside the WordPress workspaces.

The authenticated `POST /v1/wordpress/staging-database` broker endpoint takes the registered `site_id` and application `path`. It returns `not_configured`, `identity_mismatch`, or `verified`. Runtime and connection errors return HTTP 502. Staging inspection history records the verification result when the broker supports this check. The container has no network or site mounts. The probe reads the registered options table inside a read-only SQL transaction. The broker check was verified with rootless Podman, the official WordPress CLI PHP 8.3 image, and a disposable MariaDB 11.8 database. It reported an identity mismatch after the fixture’s WordPress home URL changed. Database import and refresh use separate stages.

Register a local source as `production_database` using the same fields and a production read-only account. The authenticated `POST /v1/wordpress/production-database` broker endpoint verifies that source with the same read-only query. Staging inspection history displays source and staging results separately. When both roles are registered, use separate credentials and WordPress identities. If they share a socket, use different database names and SQL users.

The authenticated `POST /v1/wordpress/database-refresh-plan` endpoint checks both registrations before a refresh. The initial plan supports single-site schemas with matching table prefixes, separate local database sockets, and up to 1,024 InnoDB tables with primary keys per schema. The two inspection accounts each need a direct schema-wide SELECT grant so the probe can see every table. The plan verifies the expected WordPress URLs and returns compatible table counts or a blocker. Staging inspection history records the compatibility result after both identities pass. This check performs no export or import.

A site may register a separate `database_refresh_candidate` with `name`, `user`, and `password_file`. The candidate uses the staging socket and must have a different schema, account, and password file from the current staging database. The plan checks that the candidate is empty using a direct candidate schema SELECT grant. Existing staging tables stay in their current schema.

Use the authenticated `POST /v1/wordpress/database-export-check` endpoint to exercise a source export on demand. The broker checks the registered source identity and table layout before exporting. Site managers can queue the same read-only check using **Check production database export** in **Run site checks**, even while the staging schemas are occupied. The pinned image must provide `mariadb-dump` compatible with the source server. The command uses a single-transaction read through the production socket. It discards the SQL and returns only the byte count, or a limit outcome above 256 MiB. Avoid concurrent schema changes during the check. No staging database writes occur.

The authenticated `POST /v1/wordpress/database-refresh-copy` endpoint streams the source into the empty candidate using separate networkless source and staging workloads. The pinned image must provide compatible `mariadb-dump` and `mariadb` clients. Give the candidate account schema-scoped SELECT, CREATE, INSERT, and UPDATE permissions for the copy and URL rewrite, with no access to the active staging schema. The broker checks the candidate table count and copied source URLs, then uses WP-CLI to rewrite URLs with serialization support while preserving GUIDs. It loads WordPress core from the registered staging workspace into a networkless container with a generated candidate-only configuration and empty content directory. The broker verifies the rewritten home and site URLs before reporting `candidate_prepared`. Staging configuration still points to its current database. If the copy fails partway, leave the partial candidate isolated and provision a fresh empty candidate before retrying.

Broker clients can supply a unique 48-character lowercase hexadecimal `key` to the copy endpoint when a protected sync artifact directory is configured. The broker saves only a completed receipt with the byte count. The authenticated `POST /v1/wordpress/database-refresh-receipt` endpoint accepts the same site, path, and key and returns the completed receipt if present. The authenticated `POST /v1/wordpress/database-refresh-verify` endpoint accepts those same fields and rechecks the candidate table layout and staging URLs without modifying either schema.

Site managers can use **Prepare staging database candidate** in **Run site checks** to queue preflight and candidate preparation. The worker reserves a receipt key before requesting the copy, so queued copies require the broker’s protected sync artifact directory. On restart, the worker uses saved history or a completed broker receipt to reconcile interrupted attempts. An attempt interrupted without a recorded result stays paused for reconciliation to avoid repeating a copy with an unknown outcome.

Set `database_cutover` with `previous_schema`, `user`, and `password_file` to enable cutover planning on the staging socket. The previous schema must already exist and be empty. Runs that include cutover check the staging schemas before beginning the production copy and check them again at approval and activation. The authenticated `POST /v1/wordpress/database-cutover-plan` endpoint requires a completed candidate receipt key. It checks for MariaDB 10.6.1 or newer, visible compatible tables, and schema-wide SELECT access for the cutover account. The separate authenticated `POST /v1/wordpress/database-cutover` endpoint executes the swap after the operator approves it and quiesces staging writes. The cutover account needs schema-scoped SELECT and ALTER and DROP on the schemas from which tables move, and CREATE and INSERT on their destinations. The broker uses one atomic rename statement to move the active tables to the empty previous schema and the candidate tables into the original staging schema. It checks table names and WordPress URLs before and after the swap. The previous tables remain available for recovery. A completed swap writes a protected cutover receipt. The authenticated cutover receipt endpoint accepts the same site, path, and key. Replaying a completed key returns the saved result without renaming tables again.

## Reach a remote production database over SSH

An operator-managed OpenSSH local forward can present the remote database socket as a private Unix socket on the broker host. Register the local forwarded path as `production_database.socket`. The broker still mounts only that socket into the network-disabled SQL workload. Keep the SSH key and host-key file with the tunnel service. WP Maintainer uses the separate read-only SQL account from the broker registry.

Run the tunnel as the broker account so it owns the local socket. Its parent directory must be protected and outside the WordPress workspaces. Configure the remote SSH account to allow Unix socket forwarding and access to the remote database socket. Pin the verified server host key in the tunnel's dedicated known-hosts file.

~~~sshconfig
Host wp-maintainer-production-db
    HostName db.example.com
    User refresh-forward
    IdentityFile /srv/wp-maintainer/ssh/production-db
    IdentitiesOnly yes
    UserKnownHostsFile /srv/wp-maintainer/ssh/production-known-hosts
    StrictHostKeyChecking yes
    BatchMode yes
    ExitOnForwardFailure yes
    StreamLocalBindMask 0177
    LocalForward /srv/wp-maintainer/db/production.sock /run/mysqld/mysqld.sock
~~~

Run `ssh -NT wp-maintainer-production-db` under an operator-managed service. Keep the tunnel available for the full export. A missing or unreachable source socket detected before copying blocks the run. Reconnect the tunnel and verify production identity before queuing a fresh attempt. If the tunnel drops during copying, the interrupted run may require receipt reconciliation and inspection of the candidate. Use the production identity check and the on-demand export check after starting or reconnecting the tunnel. The staging database keeps its separate local socket. The disposable end-to-end fixture completed the app-approved refresh with an OpenSSH client forwarding the source socket through a host-key-pinned SSH test server. [OpenSSH local forwarding settings](https://man.openbsd.org/ssh_config#LocalForward)

If the database listens on the remote host’s loopback TCP port, use `LocalForward /srv/wp-maintainer/db/production.sock 127.0.0.1:3306` instead. The remote SSH account must be allowed to forward to that destination. The broker still opens the same local Unix socket. Keep the SQL listener on loopback when the SSH host and database host are the same. The tunnel protects traffic across the SSH connection. The broker registry accepts an optional `database_transfer_timeout_seconds` setting per site. The export or copy uses 55 seconds by default and accepts values from 1 to 180 seconds. The existing 256 MiB export limit still applies. Candidate verification and URL rewriting have separate deadlines after the SQL transfer completes.

If the run reports that the production export timed out before sending SQL, the staging import did not start. Verify production identity and run the on-demand export check before queuing another refresh. If the timeout occurred during copying, review the paused run and inspect the candidate before retrying. The candidate may contain partially imported tables.

The export check can verify a production-only registration before staging is ready. A disposable MariaDB export passed through a host-key-pinned OpenSSH forward. The check refused a changed WordPress identity and reported an unavailable source when the local SSH listener was still up but its remote database socket had closed. The app records the measured byte count after a successful export. A refresh still requires staging compatibility and separate approval for cutover.

## Register the database refresh accounts

Use one protected Unix socket for the source and a different socket for staging. The candidate and previous schemas share the staging server. Add the following database fields to the site's existing broker registry entry, using the actual WordPress URLs, socket paths, table prefix, and credential file paths.

~~~json
{
  "production_database": {
    "socket": "/srv/wp-maintainer/db/production.sock",
    "name": "wordpress",
    "user": "refresh_source",
    "password_file": "/srv/wp-maintainer/credentials/refresh-source",
    "table_prefix": "wp_",
    "home_url": "https://www.example.com",
    "site_url": "https://www.example.com"
  },
  "staging_database": {
    "socket": "/srv/wp-maintainer/db/staging.sock",
    "name": "wordpress_stage",
    "user": "refresh_staging_reader",
    "password_file": "/srv/wp-maintainer/credentials/refresh-staging-reader",
    "table_prefix": "wp_",
    "home_url": "https://staging.example.com",
    "site_url": "https://staging.example.com"
  },
  "database_refresh_candidate": {
    "name": "wordpress_stage_candidate",
    "user": "refresh_candidate",
    "password_file": "/srv/wp-maintainer/credentials/refresh-candidate"
  },
  "database_cutover": {
    "previous_schema": "wordpress_stage_previous",
    "user": "refresh_cutover",
    "password_file": "/srv/wp-maintainer/credentials/refresh-cutover"
  }
}
~~~

The example uses direct schema grants. The application serving staging keeps its existing account and schema name.

| Account | Schema | Grants |
| --- | --- | --- |
| `refresh_source` | Production `wordpress` | SELECT |
| `refresh_staging_reader` | `wordpress_stage` | SELECT |
| `refresh_candidate` | `wordpress_stage_candidate` | SELECT, CREATE, INSERT, UPDATE |
| `refresh_cutover` | `wordpress_stage` | SELECT, ALTER, CREATE, DROP, INSERT |
| `refresh_cutover` | `wordpress_stage_candidate` | SELECT, ALTER, DROP |
| `refresh_cutover` | `wordpress_stage_previous` | SELECT, CREATE, INSERT |

## Run a staging database refresh

The application approval and audit routes were exercised with the real broker, disposable WordPress, and two separate MariaDB 11.8 instances under rootless Podman. The fixture supplied a successful Git preflight result. The run verified URL rewriting inside a serialized option, preservation of previous staging tables, unchanged source data, and both broker receipts. Use a single-site installation with compatible InnoDB tables. The production and staging servers use distinct local sockets. The candidate and previous schemas live on the staging server, use distinct names, and start empty.

1. In **Run site checks**, choose **Prepare database refresh for approval**. Preflight checks the registered endpoints. The broker then verifies the staging schemas, streams production data into the candidate, and rewrites and verifies the staging URLs.
2. When the run pauses for approval, suspend staging writes, including scheduled jobs and workers. Confirm that writes are paused in the approval form. WP Maintainer rechecks the candidate and queues the swap. Keep writes paused while the stage is queued or running.
3. Check that **Activate staging database candidate** succeeded. The staging application continues using its original schema name. When local staging approval is enabled, verify the HTTP check and approve local staging before the run finishes.
4. Validate staging before resuming writes. Keep the previous schema available while validating the new staging database. The next cutover requires an empty previous schema, so arrange the disposition of those tables through the staging recovery process before the next refresh.

Set `WPM_SCHEDULED_DATABASE_REFRESH=1` with `WPM_SCHEDULED_REVIEW=1` to include database refresh in scheduled reviews for sites with a broker cutover registration. The scheduled run uses the same approval gate. Other sites follow their usual review plan.

If the broker connection drops, the worker checks the completed operation receipt. On a paused run, a site manager can select **Recheck database operation receipt** to repeat that read-only check. With no completed receipt, keep the run and staging writes paused. Inspect the active, candidate, and previous schemas before attempting another copy or swap. After the broker is idle and you have inspected the schemas, **Close unconfirmed database run** releases the site for a new run while keeping the unknown outcome in history. Closing the run makes no database changes.


## Observe public WordPress core offers

Set `WPM_WORDPRESS_ORG_CORE_OFFERS=1` on the primary application to show the public WordPress.org English (US) core upgrade offer in staging inspection history and in newly saved updates audits. The request sends the installed core version and fixed `en_US` locale. The observation is independent of registered packages and has no effect on booking, preparation, or approval. Site-specific compatibility and other release channels require separate checks.

## Observe public plugin and theme offers

Set `WPM_WORDPRESS_ORG_COMPONENT_OFFERS=1` on the primary application to observe public WordPress.org update offers in staging inspection history and newly saved updates audits. The primary application sends up to 100 eligible plugin file identifiers and 100 theme directory identifiers, their declared versions, and the fixed `en_US` locale. It skips components with a declared Update URI. A missing offer can reflect a private package, a skipped component, or an unavailable check. Offers do not select or download packages.

## Prepare a WordPress core update

The managed-file updater can apply an operator-pinned WordPress ZIP to a disposable checkout. It verifies the archive SHA-256 and expected core version, checks required WordPress files, and bounds extraction. Core updates preserve plugins, themes, uploads, and site configuration. To enable broker preparation, register a core_package with path, sha256, and version for the site. The broker applies it to the saved staging commit in a disposable checkout and saves a separate incremental core bundle. Site managers can queue Prepare core update to run preflight and prepare the production, staging, and core bundles in order. The worker persists the selected version and SHA-256 before applying the package, and site history shows the saved core bundle result.

## Prepare plugin and theme packages

The managed-file updater can apply a checksum-pinned ZIP for one installed directory-based plugin or theme. It checks the entry header and expected version, restricts changes to the component’s directory, and preserves excluded files. The package must contain a single top-level directory matching the installed slug. Broker registrations use component_packages entries with kind, slug, version, sha256, and path. Plugin entries also require the main PHP filename. The broker prepares separate theme and plugin bundles in order and verifies each preceding commit and its parent before applying the next update. Site managers can use Prepare registered updates to queue the configured core, theme, and plugin packages. The worker pins each component package list before handing it to the broker. Prepare and scan registered updates adds a post-update malware scan after replaying the entire saved bundle chain in an isolated checkout. The scan fails if a required earlier bundle is missing or its commit and parent do not match the saved receipt. The broker can also assemble those verified commits into one incremental updates.bundle that requires only the original staging base. When registered update preparation completes, site managers can download the single updates bundle from site history. If the run includes a scan, assembly starts only after the scan passes. A chain with no net file changes records a no-change result.

## Run the filesystem malware scanner through the broker

Pre-pull the pinned image as the broker’s rootless Podman account.

~~~sh
podman pull ghcr.io/kpirnie/wp-malware-scanner@sha256:47ccea989d133b7a3296838f3f7714e62f3e95e9a712f8df8ee3a84c0ea238d4
~~~

The broker mounts the registered checkout read-only and runs with networking, AI, and ClamAV disabled. It validates one fresh JSON report from a per-invocation scratch directory and returns coverage and finding totals. Site managers can queue a standalone filesystem scan from Run checks. The same executor handles the pre-update and post-update scan stages. The worker saves the validated totals and coverage. Site managers can download the latest saved scan evidence for each stage of a run as JSON from site history. Scans with missing required coverage remain incomplete, including cases where a required reputation or vulnerability check cannot run offline.

## Check site availability

In the broker registry, add a `health_endpoints.local` entry to the site with `url` matching its saved local staging URL and `address` set to the IP the broker should connect to. For HTTPS with a private CA, set `ca_file` to the absolute path of its certificate bundle. For public staging, use `health_endpoints.public` with the saved public staging URL and its pinned IP. For production, use `health_endpoints.production` with the saved production URL and its pinned IP. Site managers can queue these checks from **Run site checks**. All checks require a 2xx response and do not follow redirects. Set `WPM_REQUIRE_LOCAL_STAGING_APPROVAL=1` to add a local HTTP check to new manual and scheduled review runs after staging preparation and before package scanning. Review planning requires a matching local health registration. A passing check pauses the run. **Approve local staging** checks the pinned local endpoint again before allowing the run to continue.
For HTTPS endpoints protected by HTTP Basic Auth, set `username` and `password_file` in the endpoint registration. Give the broker an absolute path to a private regular file owned by root or the broker user. The file accepts a single printable ASCII password up to 4096 bytes, including spaces, with an optional trailing newline.
Standalone HTTP checks retain the full reported commit when revision reporting is enabled and a successful response provides a valid revision. Site history displays it beside the HTTP status.

## Share a completion report

After verifying a production release, select **Generate completion report** on the review run. **Open completion report** opens an existing snapshot. The first request saves a snapshot of the site, client, verification time, and available package versions. New reports include the observed HTTP status from production verification and public staging approval when saved and, when the preflight file comparison captured it, the WordPress version in the preflight production snapshot. Users with access to the site can open existing reports through **Maintenance reports** and download a standalone HTML or plain-text copy. Use **Print report** to print or save a PDF through the browser.
Set `WPM_AUTOMATIC_COMPLETION_REPORTS=1` to queue a saved completion report when a new production verification succeeds. Generation retries after restart and uses the verifying operator’s current scope. Managers can still create reports manually. This setting does not send reports.
Set `WPM_AUTOMATIC_NO_CHANGE_AUDITS=1` to save an audit automatically when a scheduled review finishes with an empty update bundle. The worker resumes pending audits after restart. A report already saved for the run remains the saved snapshot.
Use **Generate updates audit** on a finished or paused run with WordPress inventory saved by a finished inspection attempt. The audit records observed staging inventory, including bounded lists of declared plugin and theme versions in new inspections. When preflight observes broker-registered packages, it records their versions alongside the installed WordPress version and exact plugin or theme matches. It lists observed registrations that have no matching entry in the staging inventory. It keeps the installed totals and shows when a saved version list is truncated. The audit includes aggregate differences from the production snapshot when that comparison was available. New audits also include the WordPress version from that snapshot when it was recorded. An audit created after a run completes with an empty update bundle records the prepared core, theme, and plugin package versions and that the bundle had no net managed-file changes. It includes filesystem scan coverage when a passing post-update scan identifies the exact final commit from the saved preparation chain. It does not infer available updates, license state, or deployment outcomes. Assigned readers can open and download the saved audit.
**Download email draft** exports a message with HTML and plain-text versions of the same report. The draft leaves sender and recipient fields unset for use outside WP Maintainer.
New reports include the filesystem malware scan outcome when a saved scan passed and identifies the exact approved revision. Coverage limits are noted. A passed review visual check contributes its comparison count. New completion reports include changed-path totals from saved core, theme, and plugin bundle receipts. Each total describes its whole bundle. New broker component receipts also include changed-path counts for each prepared theme and plugin, including packages with zero changes. When a package receipt records the version from the prepared checkout before the update, the completion report shows it. Plugin and theme reports can also show the staging version observed at preflight when that is the only saved version. Previously generated reports retain their saved content.
Administrators and managers assigned to the client can open **Maintenance reports** from the client page. Select an inclusive date range to view or download a summary of saved completion reports and audits. Activity dates use UTC inspection and verification times. Scheduled dates use each site's local occurrence date. In that view, the summary also counts scheduled runs without a saved audit or completion report. Site-only assignments continue to allow access to each assigned site’s report collection.
Administrators can open **Report retention** from Accounts to preview saved report counts and stored text size. Select one client or all clients, one report type or both, and a UTC cutoff or all report dates. After previewing the selection, confirm the purge with an administrator password and a fresh authenticator code. The purge records an audit event and leaves run history intact.
The initial report-retention default is 90 days. Set a different default or a client override to change the suggested preview cutoff. Saving a policy does not purge reports.
Set `WPM_AUTOMATIC_REPORT_RETENTION=1` on the primary application to enable daily cleanup. The worker uses the UTC date and each client’s applicable policy. It removes only saved reports attached to terminal runs and records the purge totals. Run history remains available.
Set `WPM_AUTOMATIC_AUDIT_RETENTION=1` to enable separate daily cleanup of administrator audit history, using 90 days unless `WPM_AUDIT_RETENTION_DAYS` is set. Cleanup preserves the account bootstrap marker used by enrollment and leaves per-run event history intact. Each purge with deletions records the cutoff and count.

## Enable the Visual Regressor worker

Set WPM_VISUAL_REGRESSOR_ORIGIN to the trusted HTTPS origin and WPM_VISUAL_REGRESSOR_TOKEN_FILE to the absolute path of a private token file. The worker uses the run’s saved production and public staging URLs to select a uniquely matching project. Site managers can use Run checks to queue a standalone visual check and review its verdict and coverage in the site history. When Visual Regressor still offers a PDF for a saved check, a site manager can download it from history. Downloads use the configured provider and check the saved project association before retrieving the file. A saved remote receipt lets a restarted worker resume polling. If polling pauses, **Resume visual polling** retries status checks against that receipt. Cancelling paused polling closes the local run and leaves the remote check alone. A booking interrupted before its receipt was saved remains paused for reconciliation. If its remote identity cannot be confirmed, a site manager can use **Abandon visual check** to record a local failure and release the site. This does not change the remote run or satisfy the staging approval gate.

## Milestone status

- Complete — repository inventory, application boundaries, and source-level inspection of both integrations.
- Complete — SQLite bootstrap, transactional versioned migrations, and the initial account and audit schema.
- Complete — encrypted credential versions, administrator bootstrap, local passwords with mandatory TOTP enrollment, one-time recovery codes, and persistent sessions.
- Complete — HTTPS login and logout, secure cookies, and same-origin CSRF protection.
- Complete — role-scoped client and site listing, creation, and assignment checks.
- Complete — administrator account provisioning, assignment controls, and password and TOTP reset with session revocation.
- Complete — non-root primary Linux image and Compose example.
- Complete — durable run and attempt records, priority and exclusive claims, workspace locking, approval, cancellation, and restart reconciliation.
- Complete — WordPress and Git site settings, immutable revisions, and active-run configuration locks.
- Complete — per-client recurrence, site inheritance and overrides, and deterministic latest-date catch-up evaluation.
- Complete — scoped installation inventory for WordPress core, plugins, and themes from staging files.
- Complete — authenticated Unix-socket broker and isolated local Git status with rootless Podman.
- Complete — Visual Regressor HTTPS API client, verified against the supplied contract with a local TLS fixture.
- Complete — malware scanner report validation, exercised using real output from a logs-only Podman fixture.
- Complete — administrator-only disable, archive, and restore controls with active-run locks and suppression of stale schedule catch-up after re-enabling.
- Complete — scoped blackout windows, durable queue holds at safe boundaries, automatic release, and audited per-run administrator overrides in the queue service.
- Complete — Linux and cgroup v2 capacity sampling, administrator-configurable limits, conservative per-stage reservations, and a restart-safe dispatcher for registered executors.
- Complete — bounded source and staging comparison for managed WordPress paths with immutable SHA-256 fingerprints and protected-path preservation.
- Complete — queued read-only staging inspections with WordPress inventory, isolated local Git status, and optional Git HTTPS branch verification. The dispatcher starts when an execution broker is configured.
- Complete — read-only maintenance preflight gate for WordPress inventory, checkout readiness, unfinished Git operations, and dated branch collisions. The dispatcher runs each enabled stage through its registered executor.
- Complete — staged update bundles, broker review publication, public staging approval, production release handoff and verification, and approved code rollback handoff.
- Complete — Visual Regressor worker integration, broker malware scanning, saved reports, and retention.
- Complete — approved single-site database refresh with support for an operator-managed SSH tunnel.
- Remaining — Multisite database refresh and acceptance testing against the deployment's registered integrations.
