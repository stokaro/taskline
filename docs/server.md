# Running the single-owner server

The optional `taskline-server` process hosts one installation. It runs the same Go core as the local app, with SQLite and a private Unix socket. HTTPS requests use that socket. The Mac can still use its own local store without a server or an account. Keep each installation under a separate OS user with a short, private data path on a local disk.

## Bootstrap

Build from the repository root with the pinned Go toolchain. Supply your own certificate chain and matching private key, readable by the service user. Use a DNS name in the certificate and an origin with no path or trailing slash. The default listener is loopback. A remote deployment needs an explicit reachable listener and firewall policy.

```sh
go build -trimpath -o taskline-server ./cmd/taskline/server
umask 077
./taskline-server init -data /srv/tl > /private/owner
./taskline-server check -data /srv/tl -origin https://tasks.example.org:8443 \
    -listen 0.0.0.0:8443 -cert /private/chain.pem -key /private/key.pem
./taskline-server serve -data /srv/tl -origin https://tasks.example.org:8443 \
    -listen 0.0.0.0:8443 -cert /private/chain.pem -key /private/key.pem
```

Run `init` once. Secure its single line of output in your secret manager. Keep it out of command arguments, browser storage, logs and URLs. The service persists a random installation ID and SHA-256 digests of random 256-bit credentials in `access.json`. A missing or malformed identity prevents startup. `check` validates identity, listener syntax, origin and key pair without binding the port. Verify DNS, certificate trust, hostname and reachability separately. Use TLS 1.3 through to the process, preserving the original Host. Do not terminate TLS on a plaintext backend.

`rotate -data /srv/tl` replaces the owner credential. `reader -data /srv/tl` issues or replaces a credential with read access to the owner's planning data. Protect its output the same way. To retire a reader run `reader -data /srv/tl >/dev/null` to discard the replacement. The `rotate` command leaves reader credentials valid. Both operations invalidate existing browser logins on subsequent requests. Previously authorized commands may still complete. There is no anonymous setup endpoint.

### Enabling server scheduling

The core owns collection, reminder occurrences and channel delivery. Without a provider store the server can manage tasks and settings, but cannot use provider credentials. To enable them, generate a random 32-byte key once in a separate private location, such as a secret mount. The directory and file must be accessible only to the service account. Keep this key outside the installation and its backups.

```sh
umask 077
( set -C && openssl rand 32 > /private/provider.key )
```

Add `-provider-key /private/provider.key` to both `check` and `serve`. The core encrypts provider values and their references together using the Go standard library's AES-256-GCM with a fresh random nonce for each write. The installation ID binds the file to this host. Writes use private staged files and atomic replacement. An existing `provider-secrets.v1` requires the original key on restart. Check the file and mount if startup reports an unavailable secret store. Do not initialize a replacement over missing data.

Provision provider secrets and pair channels through the private core on the server host. Run the existing owner CLI as the service user, with `TASKLINE_DATA_DIR` pointing to the installation's `workspace` directory and `TASKLINE_RUNTIME_DIR` to its runtime base. Keep the service running. The HTTPS command surface excludes secret entry and file operations. Hosted schedules use API adapters. Enabling this store grants no permission to run a transferred CLI or MCP profile.

The encrypted file is outside workspace snapshots. Keep a separate protected backup for recovery on the original installation. A restore on the same host retains the store identity and authority epoch. On restart, schedules whose references still match the vault can resume immediately. Review outbound access before restarting, replace any missing credentials and pair channels again after restore. A transfer to another authority advances the epoch. Re-provision credentials and pair channels on the receiving host. See [distributed scheduling](notifications.md#distributed-ownership) for delivery and retry behavior.

Open the HTTPS origin in a browser to [use the web workspace](web.md).

## API version 1

Use `Authorization: Bearer <credential>` over HTTPS. The [local contract](api-and-mcp.md) defines the parameters, results and error codes. Query strings are refused. Pass JSON as `application/json`. Request bodies are limited to 1 MiB. At most 48 requests enter the handler concurrently.

- `GET /api/v1/hello` returns `server_id`, `write` and `core`. Check the server identity, workspace, protocol, store and allowed methods before writing. File operations, local credential provisioning, MCP registration, executable configuration and process control stay on the host.
- `POST /api/v1/command` accepts one method and a parameters object. For example, send `{"method":"tasks.list","params":{"workspace_id":"<id from hello>"}}`. Read `result` or `error` even on HTTP 200. Validation, revision and idempotency checks run in the core. Retain the original key on retries after an unknown outcome. Reauthenticate on 401, check permissions on 403 and back off on 429 or 503.
- Poll `changes.list` with the workspace ID and `after_index: 0` on the first request. Record the epoch, next sequence and next index only after applying a page. Resume with `epoch`, `after_seq` and `after_index`. Refetch affected records and respect feed resets. A mutation's commit sequence cannot replace the last applied position.
- A same-origin browser can exchange a bearer for a session using `POST /api/v1/session` with its Origin header. Use the resulting `__Host-taskline` cookie alone on subsequent requests. It is Secure, HttpOnly, SameSite=Strict and scoped to the host and root path. The response and `GET /api/v1/session` return `csrf`, `write` and `expires`. Send `X-Taskline-Csrf` with the returned value on every cookie-authenticated command and on `DELETE /api/v1/session` to log out. The 64 in-memory sessions expire after eight hours or on restart. The server checks the request host, any Origin and fetch metadata. Use a dedicated origin.

## Maintenance

To move an existing workspace to or from the server follow the [authority transfer procedure](authority-transfer.md).

```sh
./taskline-server health -data /srv/tl
./taskline-server backup -data /srv/tl -out /backups/before-upgrade.sqlite
```

Health reports the core state and schema via the private socket. Also check authenticated HTTPS hello from a client. If the socket path is too long, supply the same short absolute `-runtime` directory to the service and maintenance commands. The backup path must be new, absolute and writable by the service. Backups contain sensitive planning data. Encrypt them separately, test restoration in isolation and retain the original server identity, TLS material and external secret bindings separately. A database backup grants no authority to take over another live installation.

To recover on a stopped server use `taskline-server restore -data /srv/tl -in /backups/before-upgrade.sqlite`. Restore checks the staged database against the installation and authority epoch before replacement. Use the same private data directory with its original identity, transfer journal and key. Check the returned recovery path, revoked clients and unpaired channels before restarting. A backup from a different authority requires a signed handoff.

Before an upgrade, back up, stop the old process with SIGTERM and wait for it to drain. Keep the whole data directory, including `workspace` and its high-water mark. Replace the executable, run `check`, start, verify `health` and compare the server ID and workspace IDs from hello. Check a known task and its reminders. Never start a second writer or downgrade a migrated database in place. See [migration and recovery](migrations-and-sync.md).

## Linux container

Build a minimal image with a trusted CA bundle. Keep secrets and the data directory outside the build context.

```sh
context=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$context/taskline-server" ./cmd/taskline/server
cp /etc/ssl/certs/ca-certificates.crt "$context/"
docker build -t taskline-owner:local -f deploy/server/Dockerfile "$context"
```

Provision a private persistent directory `/srv/tl` (mode 0700) owned by UID/GID 65532 in the container and a read-only certificate directory `/srv/tl-tls` accessible to that user. Run the following on the container host. Protect stdout from init, including from the container log driver.

```sh
umask 077
docker run --rm --log-driver none --network none --read-only \
    -v /srv/tl:/data taskline-owner:local init -data /data > /private/owner
docker run -d --name taskline --read-only --cap-drop ALL --security-opt no-new-privileges \
    -v /srv/tl:/data -v /srv/tl-tls:/tls:ro -p 8443:8443 taskline-owner:local \
    serve -data /data -origin https://tasks.example.org:8443 -listen 0.0.0.0:8443 \
    -cert /tls/chain.pem -key /tls/key.pem
docker exec taskline /taskline-server health -data /data
docker exec taskline /taskline-server backup -data /data -out /data/before-upgrade.sqlite
docker stop --time 60 taskline
```

Copy backups to a separate protected failure domain. Check UID mappings when using user namespaces. The image has no shell. For the container flags and browser cookie rules see the [Docker run reference](https://docs.docker.com/reference/cli/docker/container/run/) and [MDN Set-Cookie](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Set-Cookie) (checked 2027-01-01).

For a desktop cache, see [Offline work on a Mac](replica.md).

See [agent registration](agents.md) for private host enrollment, scoped grants, token rotation and revocation.

## Database engine

For an optional dedicated database, follow the [PostgreSQL conversion and recovery procedure](postgresql.md). The default server and standalone desktop continue to use SQLite.

## Inspecting a failed operation

On the server host use the private owner socket. The public HTTPS listener does not expose a diagnostic endpoint. Preview the JSON first. The second command prints a fresh preview and writes those exact bytes to a new private file. Nothing is sent to a support service.

```sh
taskline-server support -data /srv/tl
taskline-server support -data /srv/tl -out /private/review.json
```

* For a stalled collection, look up the connection UUID in `sources`. The scope number is a position in this report only. Check the last complete time, coverage, pending refresh, reason, retry time, cursor expirations and outstanding interpretations or reconciliations. A partial run does not mean the source is current. Compare the active lease deadline with the report time. A fenced job alone cannot establish why its lease ended. Match the job UUID against `history.events`. The same run ID follows an assignment to an agent.
* Compare `keys` with `metrics` before retrying. An open reservation occupies budget. An uncertain attempt can be charged after recovery even when the provider never returned token counts. Acquisition and analysis each distinguish measured, estimated, unavailable and outstanding usage. Review, attention and cost counters come from the same retained records used by the source overview. No diagnostic operation spends tokens, starts a scan, or changes the circuit breaker. These reads are successive snapshots. In-flight work can advance between them.
* Check the agent's state and credential generation. The last connection identifies the handshake, while last seen advances on valid frames in the current stream. A normal disconnect or shutdown saves the last observation. After an abrupt termination it may lag back to the handshake. Check network and certificate settings before rotating a token.
* Check `history.backup`, `history.daily` and `history.restore` separately. A failed manual operation preserves the previous success time. Missing timestamps mean no retained observation. These counters do not check that a backup file still exists. Rehearse a restore on an isolated host. A failure writing a manual checkpoint is reported by the command, so inspect its destination before trying again.

Reports contain schema and API versions, clocks, opaque identifiers, approved state codes and counts. They omit host names, labels, endpoint addresses, resource names, content, credentials, command arguments, provider responses, file paths and free-form errors. Identifiers and activity times can still be sensitive. Review the file, restrict access and delete it when investigation ends. An existing path, including a symlink, is refused.

Each list is capped at 128 entries. `omitted` counts skipped items. The private event queue holds 128 entries. A background writer flushes every five seconds and at orderly shutdown, retaining the newest 128 events for up to seven days. Startup and report reads apply the same age limit. `dropped` counts overflow and `incomplete` indicates missing or invalid observations. Each journal file is capped at 1 MiB. A separate status slot keeps the daily result even when the queue fills. Two separate single-record checkpoints retain the last manual backup and restore, and the event file retains the most recent automatic backup result. They belong to the server installation, outside the application backup. The journal is disposable while the server is stopped. It never replaces canonical receipts, budgets, or restore evidence.
