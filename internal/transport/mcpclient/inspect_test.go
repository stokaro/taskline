package mcpclient_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/mcpclient"
)

func TestInspectStdioUsesTheNegotiatedProtocol(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{
		"modern": "2026-07-28", "legacy": "2025-11-25", "explicit-legacy": "2025-11-25", "unanswered": "2025-11-25",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			spec, launches := fakeStdio(t, mode)
			out, err := mcpclient.InspectStdio(t.Context(), spec)
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, out.ProtocolVersion, qt.Equals, want)
			qt.Assert(t, out.ServerName, qt.Equals, "fixture")
			qt.Assert(t, out.Tools, qt.HasLen, 2)
			qt.Assert(t, out.Tools[0].Name, qt.Equals, "read_issue")
			qt.Assert(t, out.Tools[0].ReadOnlyHint, qt.IsTrue)
			qt.Assert(t, out.Tools[0].Definition, qt.Matches, `[a-f0-9]{64}`)
			qt.Assert(t, out.Tools[1].Name, qt.Equals, "write_issue")
			qt.Assert(t, out.Tools[1].ReadOnlyHint, qt.IsFalse)
			wantLaunches := "start\n"
			if mode == "unanswered" {
				wantLaunches += "start\n"
			}
			assertLaunches(t, launches, wantLaunches)
		})
	}
}

func TestInspectStdioRefusesModernErrorsAndRepeatedCursors(t *testing.T) {
	t.Parallel()
	for mode, expected := range map[string]string{
		"modern-error": "the MCP launcher did not establish a supported session",
		"repeat":       "the MCP tool list exceeded its bounds or repeated a cursor",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			spec, launches := fakeStdio(t, mode)
			_, err := mcpclient.InspectStdio(t.Context(), spec)
			qt.Assert(t, err, qt.ErrorMatches, expected)
			assertLaunches(t, launches, "start\n")
		})
	}
}

func fakeStdio(t *testing.T, mode string) (mcpclient.Stdio, string) {
	t.Helper()
	dir := t.TempDir()
	launcher, launches := filepath.Join(dir, "fixture server"), filepath.Join(dir, "launches.txt")
	err := os.WriteFile(launcher, []byte(fixtureServer), 0o600)
	qt.Assert(t, err, qt.IsNil)
	// Start a stable executable while parallel subtests write their scripts.
	return mcpclient.Stdio{
		Executable: "/bin/sh", Arguments: []string{launcher, mode, launches}, Directory: dir, Env: []string{"PATH=/usr/bin:/bin"},
	}, launches
}

func assertLaunches(t *testing.T, file, expected string) {
	t.Helper()
	data, err := os.ReadFile(file) // #nosec G304 -- file created under t.TempDir by the fixture server
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, string(data), qt.Equals, expected)
}

const fixtureServer = `#!/bin/sh
mode=$1
launches=$2
printf 'start\n' >> "$launches"
reply() { printf '{"jsonrpc":"2.0","id":%s,%s}\n' "$id" "$1"; }
while IFS= read -r line; do
    id=$(printf '%s\n' "$line" | sed -n 's/.*"id":\([^,}]*\).*/\1/p')
    case "$line" in
        *'"method":"server/discover"'*)
            case "$line" in *'"io.modelcontextprotocol/clientCapabilities":{}'*) ;; *) exit 5;; esac
            case "$mode" in
                legacy) reply '"error":{"code":-32601,"message":"unknown method"}' ;;
                explicit-legacy) reply '"error":{"code":-32022,"message":"unsupported","data":{"supported":["2025-11-25"]}}' ;;
                modern-error) reply '"error":{"code":-32021,"message":"canary private diagnostic"}' ;;
                unanswered) continue ;;
                *) reply '"result":{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},'\
'"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"fixture","version":"1"}}}' ;;
            esac ;;
        *'"method":"initialize"'*)
            if [ "$mode" = modern-error ]; then printf 'downgrade\n' >> "$launches"; fi
            case "$line" in *'"capabilities":{}'*) ;; *) exit 6;; esac
            reply '"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}' ;;
        *'"method":"tools/list"'*)
            case "$line" in
                *'"cursor":"more"'*)
                    case "$mode" in
                        repeat) reply '"result":{"tools":[],"nextCursor":"more"}' ;;
                        *) reply '"result":{"resultType":"complete","tools":[{"name":"write_issue","inputSchema":{"type":"object"}}]}' ;;
                    esac ;;
                *) reply '"result":{"resultType":"complete","nextCursor":"more","tools":[{"name":"read_issue",'\
'"inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true,"destructiveHint":false}}]}' ;;
            esac ;;
        *'"method":"tools/call"'*) printf 'tool called\n' >> "$launches"
            reply '"result":{"resultType":"complete","content":[{"type":"text","text":"read result"}]}' ;;
    esac
done
`

func TestReadChecksTheCurrentToolBeforeCalling(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"modern", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			spec, launches := fakeStdio(t, mode)
			inv, err := mcpclient.InspectStdio(t.Context(), spec)
			qt.Assert(t, err, qt.IsNil)
			for _, r := range []mcpclient.Read{
				{Name: "read_issue", Definition: "changed"},
				{Name: "write_issue", Definition: inv.Tools[1].Definition},
				{Name: "read_issue", Definition: inv.Tools[0].Definition, Classification: "write"},
			} {
				_, err = mcpclient.ReadStdio(t.Context(), spec, r)
				qt.Assert(t, err, qt.IsNotNil)
			}
			assertLaunches(t, launches, strings.Repeat("start\n", 4))
			body, err := mcpclient.ReadStdio(t.Context(), spec, mcpclient.Read{
				Name: "read_issue", Definition: inv.Tools[0].Definition, Arguments: map[string]any{},
			})
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, string(body), qt.Equals, "read result")
			assertLaunches(t, launches, strings.Repeat("start\n", 5)+"tool called\n")
		})
	}
}

func TestVisitUsesOneCheckedSession(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	spec, launches := fakeStdio(t, "modern")
	var count int
	data, err := mcpclient.VisitStdio(t.Context(), spec, func(_ context.Context, inv mcpclient.Inspection) (*mcpclient.Invocation, error) {
		count++
		c.Assert(inv.Tools, qt.HasLen, 2)
		d := inv.Tools[0].Current
		c.Assert(d.ReadOnly, qt.IsTrue)
		c.Assert(d.Destructive, qt.IsFalse)
		c.Assert(d.ExplicitWrite, qt.IsFalse)
		c.Assert(d.Digest, qt.Matches, `[a-f0-9]{64}`)
		c.Assert(inv.Tools[1].Current.ExplicitWrite, qt.IsFalse)
		encoded, merr := json.Marshal(inv)
		c.Assert(merr, qt.IsNil)
		c.Assert(strings.Contains(string(encoded), d.Digest), qt.IsFalse)
		c.Assert(d.Schema, qt.Equals, `{"type":"object"}`)
		return &mcpclient.Invocation{Name: d.Name, Arguments: map[string]any{}}, nil
	})
	c.Assert(err, qt.IsNil)
	c.Assert(string(data), qt.Equals, "read result")
	c.Assert(count, qt.Equals, 1)
	assertLaunches(t, launches, "start\ntool called\n")
	for _, stop := range []error{nil, errors.New("changed classification")} {
		data, err = mcpclient.VisitStdio(t.Context(), spec, func(context.Context, mcpclient.Inspection) (*mcpclient.Invocation, error) {
			return nil, stop
		})
		c.Assert(err, qt.ErrorIs, stop)
		c.Assert(data, qt.IsNil)
	}
	assertLaunches(t, launches, "start\ntool called\n"+strings.Repeat("start\n", 2))
	_, err = mcpclient.VisitHTTP(t.Context(), "http://invalid", "canary", http.DefaultTransport, nil)
	c.Assert(err, qt.IsNotNil)
}
