# Registering a remote collection host

Use the server owner's private socket or a separately registered admin MCP client on that host. Web sessions, Mac replicas and ordinary MCP clients cannot issue tokens. Enrolling does not install a connector or grant access to vendor accounts. Configure those separately on the execution host. See [the execution contract](connectors-and-agents.md).

## First enrollment

Build `go build -trimpath -o taskline-agent ./cmd/taskline/agent` for the host. Start the [owner server](server.md). As its service user, create a uniquely named record. The example uses a synthetic source and profile. Replace both IDs and match the actual resource and allowed acquisition capability, or omit `-grant` to allow no work. Each record allows up to 32 distinct grants.

```sh
umask 077
taskline-server agents create -data /srv/tl -name travel \
  -grant '{"connection_id":"00000000-0000-4000-8000-000000000002","profile_id":"00000000-0000-4000-8000-000000000003","capability":"delta","resource":"team/alpha"}' \
  > /private/issuance.json
taskline-server agents list -data /srv/tl
```

If the server uses a custom `-runtime`, pass it to the admin command too. The list shows `awaiting_connection`. Deliver the issuance response privately to the designated service user on the worker. On that host, specify the trusted server address independently and install the receipt on standard input.

```sh
taskline-agent enroll -data /srv/tl-agent -address tasks.example.org:8444 < /private/issuance.json
```

The worker stores the token in `enrollment.json` (0600) under a private directory (0700). Remove the temporary receipts on both hosts. Avoid shell arguments, command transcripts, support bundles and shared storage for tokens. The server persists a SHA-256 digest of a random 256-bit bearer. Only creation and reset return a bearer. If the response is lost, look up the record and reset it. Enrolling alone does not start a stream.

## Rotation and revocation

Use the ID and administrative revision returned by list or status. A stale revision fails. A reconnect changes the connection epoch independently of that revision.

```sh
taskline-server agents status -data /srv/tl -id "$id"
taskline-server agents reset -data /srv/tl -id "$id" -revision "$revision" > /private/replacement.json
```

Stop the worker, deliver the new receipt privately, repeat enrollment with `-replace`, then discard both receipts. Only a higher token version for the same ID and address can replace the existing enrollment. Reset preserves the enabled setting. Reset, `disable` and `delete` fence the previous session and cancel its leases. Use `enable` after a disable. Each operation takes `-id` and the current `-revision`. Delete is permanent. To change the assigned resources, delete and enroll a new ID.

The server keeps a private registry per installation and authority epoch under `agents/`. It retains tombstones and the last 256 administrative changes with actor, action, agent ID, revision and time. Workspace backups, transfers and replica snapshots exclude enrollment. After changing authority, register agents on the new authority and provision their new private directories. Do not copy or roll back the old registry.

## MCP

An administrator with access to `agents.manage` can use `agents_list`, `agents_status`, `agents_create`, `agents_reset`, `agents_disable`, `agents_enable` and `agents_delete`. Changes to existing records require `id` and `expected_revision`. Supply `name` and optional `grants` on creation. Use creation and reset only with a trusted admin client whose handling of the one-time token is appropriate. Prefer the CLI if a client saves or forwards its transcript.

## Start the outbound stream

Set `-agent-listen 0.0.0.0:8444` on both `taskline-server check` and `taskline-server serve` to enable the optional worker endpoint. Limit the exposed networks to the ones you intend to use. It shares the HTTPS service's certificate and key. The certificate must cover the address provisioned on the host. A worker only makes outgoing connections. It needs no inbound port or client certificate.

```sh
taskline-agent serve -data /srv/tl-agent
# For a private CA, use its trusted signing certificate instead of system roots.
taskline-agent serve -data /srv/tl-agent -ca /private/ca.pem
```

Run only one of these commands. Stop the service before replacing enrollment. The client verifies the server under TLS 1.3 and supplies its bearer as RPC metadata. Temporary network failures retry with randomized exponential backoff from half a second up to one minute. Authentication or protocol refusals stop the client. Check the trusted CA, the server version and the admin status before rotating credentials. A duplicate connection with a valid token replaces its predecessor.

The [version 1 protobuf contract](../api/agent/v1/stream.proto) declares a duplex stream, with independent increasing frame numbers per direction and one server-assigned epoch per connection. The default heartbeat period is 10 seconds. Three missed periods end an idle stream. Writes time out after two periods. Each direction reads at most one frame ahead of its handler. Both peers enforce one active attempt and one outstanding chunk, up to 64 KiB per chunk and 128 chunks per result. The RPC message limit including fields is 68 KiB. Server enrollment grants and advertised capabilities must both allow the offered read. An accepted resume uses the server's next chunk for the exact attempt and fence, on a fresh epoch. Discard a cursor the server declines to resume.

### Regenerating the bindings

The v1.35.2 message generator emits ordinary byte literals for file descriptors. This preserves the repository ban on importing unsafe outside the secrets adapter. The application still links the protobuf runtime pinned by go.mod.

Generate the two Go outputs from the repository root using the following versions. Only the exact output paths use the upstream generator's formatting and naming conventions. The rest of the code, including hand-written transport validation, uses the normal lint and formatting rules.

```sh
python3 -m venv /tmp/taskline-proto
. /tmp/taskline-proto/bin/activate
python -m pip install grpcio-tools==1.86.1
GOBIN="$VIRTUAL_ENV/bin" go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.35.2
GOBIN="$VIRTUAL_ENV/bin" go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
python -m grpc_tools.protoc -I . --go_out=paths=source_relative:. \
  --go-grpc_out=paths=source_relative:. api/agent/v1/stream.proto
git diff --exit-code -- api/agent/v1
```

See the [gRPC Go API](https://pkg.go.dev/google.golang.org/grpc@v1.86.0) and [protobuf Go generated code guide](https://protobuf.dev/reference/go/go-generated/). Binding generation and loopback TLS interoperability were checked on 2027-01-01.
