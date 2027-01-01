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

## Schedule a private worker read

An idle stream alone cannot read a source. The server needs a source connection, a scoped grant and a schedule. The host needs a matching private reader. Version 1 accepts selective Slack or Jira reads using a pinned MCP tool, optionally with installed CLI selection.

1. Choose a new UUIDv4 for the worker. On the running server host follow [private CLI setup](server.md). Create the connection with that UUID as the host and record the connection ID and `access_profile_id`. Use an organization the owner has created.
2. Create and enroll the worker as above. Pass `-id` with the same UUID and `-grant` with the exact IDs, capability and resource. Multiple grants may share an agent. Never give the server the source token, MCP configuration or installed CLI home.
3. On the worker, inspect the read tool and author a private file such as `/private/profiles.json` (0600). Its `reader` uses the [pinned reader format](connectors-and-agents.md) with an explicit `"classification":"read"`. Substitute the actual locally verified definition digest. A launcher runs with the worker's filesystem privileges. Approve only a trusted foreground program that keeps its children in the same process group and waits for them. Detached descendants are unsupported. Restart after changing profiles.
4. Start the agent and schedule collection through the server owner's private socket. Check the source runs and review the resulting proposals. A general analysis key can process an accepted task. No analysis key gains source access through this path.

```sh
# Server host
taskline source add slack TTEAM/UMEMBER/northwind CPLANNING --organization ORGANIZATION_ID \
  --engine mcp --host AGENT_UUID --capability search --json
umask 077
taskline-server agents create -data /srv/tl -id AGENT_UUID -name travel \
  -grant '{"connection_id":"CONNECTION_ID","profile_id":"PROFILE_ID","capability":"search","resource":"CPLANNING"}' \
  > /private/issuance.json
```

```json
[{
  "connection_id": "CONNECTION_ID",
  "profile_id": "PROFILE_ID",
  "reader": {
    "classification": "read",
    "provider": "slack",
    "organization_id": "ORGANIZATION_ID",
    "account": "TTEAM/UMEMBER/northwind",
    "resource": "CPLANNING",
    "executable": "/absolute/path/reader",
    "directory": "/private/work",
    "tool": "read_messages",
    "definition_sha256": "LOCAL_DEFINITION_DIGEST"
  }
}]
```

```sh
# Worker, after enrollment
taskline-agent serve -data /srv/tl-agent -profiles /private/profiles.json

# Server host
taskline source schedule CONNECTION_ID CPLANNING --revision 0 --every 15m --capability search
taskline source refresh CONNECTION_ID CPLANNING
taskline source runs CONNECTION_ID CPLANNING
```

For installed selection, choose `agent_cli` and `model_assisted` at registration, then `model_assisted` in the grant and schedule. Add the documented `cli` and `budget_id` fields to the private reader. Provision a matching organization budget on the server. Pass `-agent-budgets /private/budgets.json` to the server's check and serve commands. That private 0600 file maps profile IDs to accounting references, for example `{"PROFILE_ID":{"engine":"claude","credential_id":"CREDENTIAL_ID"}}`. The allowed engines are `claude` and `codex`. The server reserves 65,536 tokens before offering the read. An offline host or an explicit refusal before the start acknowledgement costs zero. An uncertain submission consumes the reservation conservatively. A valid no-model response releases it. No vendor key is transmitted.

### Interruption and coverage

The server persists the offer in `agent-jobs` before sending. The host waits for acknowledgement of its acceptance. Each attempt has a fixed two-minute ceiling capped by the source run's lease. Heartbeats keep the stream live. They cannot extend that deadline. The worker writes a single private `result.json` before sending any bytes. It retains all chunks until a terminal receipt or a fresh handshake fences the attempt. The server stages at most 8 MiB per active read in memory and keeps one latest receipt per agent. A reconnect uses the authoritative cursor. A restarted authority fences incomplete claims and replays still-valid committed receipts. An interrupted read may need to run again under a fresh lease. External billing cannot be made exactly once.

The authority checks the input digest, window, coverage, usage and the selected items again. Only the normal source transaction can publish evidence and advance progress. Both search and model selection have partial coverage. Neither establishes that missing items were deleted. A stale grant, expired attempt, invalid page or incomplete transmission cannot produce a current complete scan. Cancellation ends the local reader and its command group once it reaches the worker. A disconnected worker has its own deadline.
