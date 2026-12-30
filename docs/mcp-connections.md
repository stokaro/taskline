# Using an external MCP connection

The local owner can register a tool server for model-assisted analysis. In **Settings → Source Coverage → MCP Connections**, choose **Add Connection**, select an organization or Personal, then enter the provider, account and resource. **Configure** sets the transport and credentials. Editing or disconnecting applies immediately. Each source ID has its own private profile, grant, inventory, permissions and history. The same server can serve several independent accounts. Tools cannot register or modify connections on behalf of an MCP client.

For the equivalent CLI operation, register a local search identity, then use its returned connection ID.

```sh
taskline source add slack TTEAM/UMEMBER/northwind CPLANNING --organization ORGANIZATION_ID --engine mcp --host local --capability search
taskline source mcp configure CONNECTION_ID --profile-file /private/path/connection.json
taskline source mcp status CONNECTION_ID
taskline source mcp refresh CONNECTION_ID
```

Omit the organization for a personal connection. The private file can also be supplied on standard input. Supply a complete replacement on edit. The maximum JSON size is 16 KiB. Choose either a trusted local executable with an absolute working directory, or an HTTPS URL without user info, query or fragment.

```json
{
  "executable": "/absolute/path/reader",
  "directory": "/absolute/path/work",
  "arguments": ["--stdio"],
  "env": ["ACCOUNT=example"],
  "collect_tool": "read_window"
}
```

```json
{"endpoint":"https://tools.example.test/mcp"}
```

The child receives a minimal PATH and the explicitly configured environment. A recognized package launcher also gets its own directory on PATH for its runtime. Keep credentials out of arguments and URLs. Only select programs and working directories you trust. Version recognition does not verify installed binaries or their dependencies.

## Authorization and privacy

For a protected HTTP endpoint, choose **Authorize** or run `taskline source mcp login CONNECTION_ID` and open the returned private URL. Complete the login within five minutes and reload status. The helper uses the MCP Go SDK authorization code flow with PKCE, a state-checked IPv4 loopback callback and a resource indicator for the connection on authorization, exchange and refresh. It refuses redirects on its own HTTP requests. An authorization challenge does not cause a write to be retried.

A registered client can supply `client_id`, `issuer`, an optional `client_secret` and a registered loopback `redirect_port`. For a private client the issuer must use HTTPS. The callback path is `/callback`. Without a client ID, Taskline attempts Dynamic Client Registration. If that path cannot complete, the owner can supply registered client information and retry. Client ID Metadata Documents remain unavailable until Taskline has a public metadata URL.

The Go helper stores private state through the connector SecretStore, separate from workspace data. The helper writes parts to an alternate slot before publishing its pointer. A missing or corrupt part fails closed. Backup and export omit this private state. Reconfigure on another Mac. **Disconnect** or `taskline source mcp remove CONNECTION_ID` clears the local grant, configuration and private receipts. Revoke the grant separately with the provider if needed. A disabled marker prevents fallback to a former [pinned profile](connectors-and-agents.md#configuring-a-pinned-external-read).

## Reviewing a tool call

```sh
taskline source mcp set CONNECTION_ID TOOL read
taskline source mcp set CONNECTION_ID TOOL write
taskline source mcp set CONNECTION_ID TOOL off
taskline analyze TASK_ID --model MODEL --endpoint https://api.example.test --mcp CONNECTION_ID
taskline source mcp history CONNECTION_ID
taskline source mcp approve CONNECTION_ID CALL_ID
taskline source mcp decline CONNECTION_ID CALL_ID
```

Choose just one permission for each tool. The separate `trust-current` action marks all tools currently present as read, including ones capable of side effects. Use it only after verifying them. It does not grant future names. The first successful inventory establishes annotation-based permissions. A new unlisted name after that starts as write. The helper compares hashes at each visit and retains the most recent 40 change notifications. It remembers missing tools. An added optional field or changed description alone leaves reads available. Removed read-only hints and new destructive hints narrow access even after a user override.

The analysis checks every task origin against the connection and includes the connection origin in model-key selection. It offers tools only to an eligible API run. It treats descriptions and responses as untrusted text. A run selects at most one tool. A read can produce a verbatim excerpt after a second eligibility check. An excerpt from the tool carries the connection and its original organization. A proposal with `approval_required` makes no write. **Review Write** shows the target and exact JSON arguments. Only that proposal ID can be approved. A changed input, key, permission, endpoint or tool definition can invalidate approval. Decline a stale proposal and begin a fresh analysis.

History is private planning data. It records at most 32 recent calls with up to 8 KiB of arguments per call. Pending approvals and uncertain writes are protected from eviction. If a response was lost, check the server before making any new request. Status reports a bounded failure category and keeps the last error after a later successful check. Do not paste login URLs, profiles or history into diagnostics.

## Collection and protocol

Scheduled acquisition uses the [Slack or Jira window contract](connectors-and-agents.md#configuring-a-pinned-external-read). Set `collect_tool` to a read operation accepting account, resource, since, until and limit. A result must identify the same window's account and resource and carry the normalized items and truncation flag. Ordinary catalog operations remain available for API analysis. A catalog permission alone provides no conversion from vendor response formats. Discovery and execution share a session. An owner edit during the request invalidates the response before it reaches the collector.

The client probes `server/discover` for MCP 2026-07-28 and supports the 2025-11-25 compatibility handshake. It advertises no sampling, elicitation or roots. See [the transport and authorization references](connectors-and-agents.md) and [the pinned SDK](https://github.com/modelcontextprotocol/go-sdk/tree/v1.8.0/auth).

## Catalog evidence

Checked against the linked upstream definitions on 2026-12-30. [Catalog fixtures](../internal/mcptools/testdata/catalog.json) record the relevant tool and parameter projections. Other tools and unrelated presentation fields are omitted. These are source-based fixtures. No provider account, live catalog or package installation was used.

| Full endpoint or launcher arguments | Reviewed definition | Fixed input |
| --- | --- | --- |
| `https://api.githubcopilot.com/mcp/` | [GitHub get_me](https://github.com/github/github-mcp-server/blob/main/pkg/github/__toolsnaps__/get_me.snap) | None |
| `npx -y @modelcontextprotocol/server-slack@0.6.2` | [Slack slack_list_channels](https://github.com/modelcontextprotocol/servers-archived/blob/main/src/slack/index.ts) | limit 100 |
| `npx -y @tacticlaunch/mcp-linear@1.4.6` | [Linear linear_getViewer](https://github.com/tacticlaunch/mcp-linear/blob/main/src/tools/definitions/user-tools.ts) | None |
| `npx -y @gongrzhe/server-gmail-autoauth-mcp@1.1.11` | [Gmail list_email_labels](https://github.com/GongRzhe/Gmail-MCP-Server/blob/main/src/index.ts) | None |
| `uvx mcp-atlassian==0.25.2` | [Atlassian jira_get_all_projects](https://github.com/sooperset/mcp-atlassian/blob/main/src/mcp_atlassian/servers/jira.py) | include_archived false |

Only the exact arguments and an executable in `/opt/homebrew/bin` or `/usr/local/bin` qualify. The server name grants no trust. An incompatible schema requires review. A catalog read uses the vetted arguments only, omits fixed fields from the model's schema and rejects attempts to supply or override them. The helper adds fixed values itself. [Policy tests](../internal/mcptools/policy_internal_test.go) cover changes in nested schemas, annotations, parameter sets and names using synthetic variations.
