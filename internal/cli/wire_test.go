package cli_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// wireCore answers each method with a fixed result and records what the
// commands sent, so a transcript shows the request next to the output that
// its answer produces. A method without a result is refused.
type wireCore struct {
	c       *qt.C
	replies map[string]string

	mu    sync.Mutex
	sent  []string
	conns []net.Conn
}

// serveWire listens where the commands look and answers from replies.
func (h *harness) serveWire(replies map[string]string) *wireCore {
	h.c.Helper()
	ln, _ := h.listen()
	w := &wireCore{c: h.c, replies: replies}
	var sessions sync.WaitGroup
	sessions.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			w.mu.Lock()
			w.conns = append(w.conns, conn)
			w.mu.Unlock()
			sessions.Go(func() { w.session(conn) })
		}
	})
	// A command that failed can leave its connection open, so the core
	// ends the sessions itself.
	h.c.Cleanup(func() {
		h.c.Check(ln.Close(), qt.IsNil)
		w.mu.Lock()
		for _, conn := range w.conns {
			h.c.Check(conn.Close(), qt.IsNil)
		}
		w.mu.Unlock()
		sessions.Wait()
	})
	return w
}

func (w *wireCore) session(conn net.Conn) {
	frames := local.NewFrameReader(conn, ipc.MaxFrameSize)
	for {
		frame, err := frames.Next()
		if err != nil {
			return
		}
		var req struct {
			ID     jsontext.Value `json:"id"`
			Method string         `json:"method"`
			Params jsontext.Value `json:"params"`
		}
		if !w.c.Check(json.Unmarshal(frame, &req), qt.IsNil) {
			return
		}
		answer := `"result":` + w.replies[req.Method]
		switch {
		case req.Method == ipc.MethodHello:
			answer = `"result":{"api":{"major":1,"minor":0},"workspaces":[{"id":"` + wsID + `","kind":"local"}]}`
		case w.replies[req.Method] == "":
			answer = `"error":{"code":-32000,"message":"no reply for ` + req.Method + `"}`
			fallthrough
		default:
			w.mu.Lock()
			w.sent = append(w.sent, "> "+req.Method+" "+string(req.Params))
			w.mu.Unlock()
		}
		reply := jsontext.Value(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,` + answer + `}`)
		if !w.c.Check(reply.Compact(), qt.IsNil, qt.Commentf("%s", reply)) {
			return
		}
		if _, err := conn.Write(append(reply, '\n')); !w.c.Check(err, qt.IsNil) {
			return
		}
	}
}

// take returns the requests since the last call.
func (w *wireCore) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	sent := w.sent
	w.sent = nil
	return sent
}

// line is one command of a wire transcript with its standard input.
type line struct {
	stdin string
	args  []string
}

func words(s string) line { return line{args: strings.Fields(s)} }

// wireTranscript runs the commands and returns the transcript of each,
// with the requests it sent.
func (h *harness) wireTranscript(w *wireCore, script []line) string {
	h.c.Helper()
	var out strings.Builder
	for _, l := range script {
		h.env.Stdin = nil
		if l.stdin != "" {
			h.env.Stdin = strings.NewReader(l.stdin)
		}
		text := h.transcript([][]string{l.args})
		command, rest, _ := strings.Cut(text, "\n")
		out.WriteString(command + "\n")
		for _, s := range w.take() {
			out.WriteString(s + "\n")
		}
		out.WriteString(rest)
	}
	// The keys are numbered: the secret scan reads a UUID next to
	// idempotency_key as a key, and a number still shows which requests
	// share one.
	keys := map[string]string{}
	text := idempotencyKey.ReplaceAllStringFunc(out.String(), func(key string) string {
		if keys[key] == "" {
			keys[key] = `"idempotency_key":"KEY ` + strconv.Itoa(len(keys)+1) + `"`
		}
		return keys[key]
	})
	// encoding/json/v2 picks one of two verbs at random in each process, so
	// that nothing depends on its messages.
	return strings.ReplaceAll(text, "unable to unmarshal", "cannot unmarshal")
}

var idempotencyKey = regexp.MustCompile(`"idempotency_key":"[0-9a-f-]{36}"`)

func mutationReply(member, entity string) string {
	return `{"outcome":"applied","command":"","commit_seq":7,"` + member + `":` + entity + `}`
}

const (
	wireTask     = "3c2b1a09-8f7e-4d6c-9b5a-4e3d2c1b0a9f"
	wireGroup    = "4a3b2c1d-0e9f-4a8b-b7c6-d5e4f3a2b1c0"
	wireItem     = "7bed8af9-9780-4124-ba8e-ac522d2cbb5c"
	wireEvidence = "709fbad7-bdf1-42ae-af33-5c45c2fb76d2"
)

const contextItemJSON = `{"id":"` + wireItem + `","group_id":"` + wireGroup + `","revision":2,
	"statement":{"kind":"decision","state":"current","text":"Review on Fridays."},
	"observed_at":"2026-11-27T09:08:00Z","recorded_at":"2026-11-27T09:08:00Z","recorded_by":"` + ownerID + `"}`

const reviewJSON = `{"id":"` + wireItem + `","task_id":"` + wireTask + `","revision":3,"state":"satisfied",
	"review_at":"2026-12-01T09:00:00Z","time_zone":"UTC"}`

const flowJSON = `{"flow_id":"refresh","record_id":"` + wireItem + `",
	"revision":2,"latest_version":2,"active_version":1,"previous_version":0}`

func proposalJSON(revision string) string {
	return `{"id":"` + captureProposalID + `","revision":` + revision + `,"state":"pending"}`
}

func scheduleJSON(adaptive string) string {
	return `{"connection_id":"` + sourceConnectionID + `","resource":"` + sourceResource + `","revision":4,
		"next_at":"2026-12-01T09:30:00Z","reason":"scheduled"` + adaptive + `}`
}

// wireReplies holds one answer for every method these commands call.
func wireReplies() map[string]string {
	proposal := mutationReply("proposal", proposalJSON("5"))
	credential := `{"outcome":"applied","command":"","commit_seq":7,
		"affected":[{"kind":"credential","id":"` + wireItem + `","revision":6}]}`
	flow := `{"outcome":"applied","command":"","commit_seq":7,
		"flow":` + flowJSON + `}`
	replies := map[string]string{
		ipc.MethodAttentionGet: `{"configured":false}`,
		ipc.MethodAttentionSet: mutationReply("attention", `{"scope":"task","subject_id":"`+wireTask+`","revision":2,
			"treatment":"digest","recorded_at":"2026-11-27T09:08:00Z"}`),
		ipc.MethodSourcesMCP: `{"status":{"connected":true,"transport":"http","health":"unchecked","policy":{"tools":[]},"notifications":[]}}`,
		ipc.MethodSourcesList: `{"connections":[{"id":"` + sourceConnectionID + `","provider":"github","account":"example",
			"resources":["repo:example/project","repo:example/guide"]}],
			"schedules":[` + scheduleJSON("") + `,` + scheduleJSON(`,"adaptive_reason":"source_changed"`) + `]}`,
		ipc.MethodSourcesRuns: `{"runs":[{"started_at":"2026-12-01T09:30:00Z","trigger":"scheduled","state":"failed",
			"coverage":"partial","changes":12,"failure":"rate_limited"}]}`,
		ipc.MethodSourcesSetSchedule: mutationReply("source_schedule", scheduleJSON("")),
		ipc.MethodSourcesAdd: mutationReply("source_connection", `{"id":"`+sourceConnectionID+`","revision":1,
			"provider":"github","account":"example"}`),
		ipc.MethodSourcesSetToken: `{"id":"` + sourceConnectionID + `","provider":"github","account":"example"}`,
		ipc.MethodProposalsList: `{"more":true,"proposals":[
			{"proposal":` + proposalJSON("3") + `,"source":{"resource":"repo:example/project"},"evidence":{"title":"Renew","excerpt":"Due Friday"}},
			{"proposal":{"id":"` + wireItem + `","revision":1,"state":"pending"},
				"source":{"resource":"list"},"evidence":{"title":"Call","excerpt":""}}]}`,
		ipc.MethodProposalsAttach: proposal, ipc.MethodProposalsAssociate: proposal, ipc.MethodProposalsSeparate: proposal,
		ipc.MethodProposalsAccept: proposal,
		ipc.MethodCredentialsList: `{"credentials":[
			{"id":"` + wireItem + `","name":"Planning","provider":"openai","scope":"organization","organization_id":"` + wireGroup + `",
				"revision":2,"state":"active","health":{"state":"backoff","next_retry_at":"2026-12-01T09:30:00Z"}},
			{"id":"` + wireTask + `","name":"Own","provider":"anthropic","scope":"general",
				"revision":1,"state":"paused","health":{"state":"healthy"}}]}`,
		ipc.MethodCredentialsPause: credential, ipc.MethodCredentialsResume: credential, ipc.MethodCredentialsEnable: credential,
		ipc.MethodCredentialsDisable: credential, ipc.MethodCredentialsReplaceSecret: credential, ipc.MethodCredentialsSetBudget: credential,
		ipc.MethodFlowsGet:  flowJSON,
		ipc.MethodFlowsRuns: `{"runs":[]}`, ipc.MethodFlowsSuggest: `{"state":"suggested"}`,
		ipc.MethodFlowsDefine: flow, ipc.MethodFlowsActivate: flow, ipc.MethodFlowsShadow: flow,
		ipc.MethodAnalyzeNotes:       `{"state":"excerpt","task_id":"` + wireTask + `","confidence":"high","excerpt":"Due Friday"}`,
		ipc.MethodContextItemsList:   `{"items":[{"item":` + contextItemJSON + `,"verification":"current"}],"more":false}`,
		ipc.MethodContextItemsGet:    `{"item":` + contextItemJSON + `,"verification":"due"}`,
		ipc.MethodContextItemsRecord: mutationReply("context_item", contextItemJSON),
		ipc.MethodContextChanges:     `{"changes":[],"more":false,"coverage_incomplete":true}`,
		ipc.MethodContextMarkSeen: mutationReply("context_seen",
			`{"kind":"group","target_id":"`+wireGroup+`","change_ids":[12,14],"marked":2}`),
		ipc.MethodReviewsList: `{"reviews":[],"more":false}`,
		ipc.MethodReviewsSet:  mutationReply("review", reviewJSON), ipc.MethodReviewsResolve: mutationReply("review", reviewJSON),
	}
	return replies
}

func TestSourceCommandsOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	w := h.serveWire(wireReplies())
	schedule := "source schedule " + sourceConnectionID + " " + sourceResource + " "
	matchGolden(c, "wire_sources.golden", h.wireTranscript(w, []line{
		words("source list"),
		words("source list --json"),
		{stdin: `{"endpoint":"https://tools.example.test"}`, args: strings.Fields("source mcp configure " + sourceConnectionID)},
		{stdin: " ", args: strings.Fields("source mcp configure " + sourceConnectionID)},
		words("source mcp status " + sourceConnectionID),
		words("source mcp set " + sourceConnectionID + " fetch read"),
		words("source mcp set " + sourceConnectionID + " fetch"),
		words("source mcp trust-current " + sourceConnectionID),
		words("source mcp login " + sourceConnectionID),
		words("source mcp refresh " + sourceConnectionID),
		words("source mcp history " + sourceConnectionID),
		words("source mcp decline " + sourceConnectionID + " call-id"),
		words("source mcp approve " + sourceConnectionID + " call-id"),
		words("source mcp remove " + sourceConnectionID),
		words("source mcp unsupported " + sourceConnectionID),
		words("source mcp history " + sourceConnectionID + " --profile-file unused"),
		words("source runs " + sourceConnectionID + " " + sourceResource),
		words("source runs " + sourceConnectionID + " " + sourceResource + " --limit 2 --json"),
		words("source add github example repo:example/project repo:example/guide --capability search,delta"),
		{stdin: "synthetic-source-token\n", args: strings.Fields("source set-token " + sourceConnectionID)},
		{stdin: `{}`, args: strings.Fields("source set-token --profile " + sourceConnectionID)},
		{stdin: "synthetic-source-token\n", args: strings.Fields("source set-token " + sourceConnectionID + " --json")},
		{stdin: "  \n", args: strings.Fields("source set-token " + sourceConnectionID)},
		words(schedule + "--every 1s --revision 0"),
		words(schedule + "--every 90m --adaptive-min 1s --adaptive-max 2h --jitter 0s --revision 3"),
		words(schedule + "--every 90m --adaptive-min 15m --adaptive-max 1s --paused --revision 3"),
		words(schedule + "--every 1h --revision -1"),
		words(schedule + "--every 1h --jitter -1s --revision 0"),
		words(schedule + "--every 1h --jitter 1500ms --revision 0"),
		words(schedule + "--every 999ms --revision 0"),
		words(schedule + "--every 1500ms --revision 0"),
		words(schedule + "--every 1h --adaptive-min 0s --adaptive-max 2h --revision 0"),
		words(schedule + "--every 1h --adaptive-min 1s --adaptive-max 0s --revision 0"),
		words(schedule + "--every 1h --adaptive-min 1500ms --adaptive-max 2h --revision 0"),
		words(schedule + "--every 1h --adaptive-min 1s --adaptive-max 2500ms --revision 0"),
	}))
}

func TestProposalCommandsOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	replies := wireReplies()
	w := h.serveWire(replies)
	attach := "proposal attach " + captureProposalID + " " + wireTask
	associate := "proposal associate " + captureProposalID + " " + wireItem
	matchGolden(c, "wire_proposals.golden", h.wireTranscript(w, []line{
		words("proposal list"),
		words("proposal list --attention review --related-to " + wireItem + " --json"),
		words("proposal list --attention held --after " + wireItem),
		words("proposal list --state pending,accepted --after " + wireItem + " --limit 2 --json"),
		words("proposal list --state lost"),
		{args: []string{"proposal", "list", "--after", ""}},
		words(attach + " --revision 1 --task-revision 1"),
		words(attach + " --revision 0 --task-revision 1"),
		words(attach + " --revision 1 --task-revision 0"),
		words(associate + " --revision 1 --anchor-revision 2"),
		words("proposal separate " + captureProposalID + " --revision 1"),
		words("proposal separate " + captureProposalID + " --revision 0"),
		words("proposal accept " + captureProposalID + " --revision 2 --group " + wireGroup),
		{args: []string{"proposal", "accept", captureProposalID, "--revision", "2", "--group", ""}},
	}))

	// The last page and an empty one name no further page.
	for _, more := range []string{`{"more":false,"proposals":[{"proposal":` + proposalJSON("3") + `}]}`, `{"more":true,"proposals":[]}`} {
		h := newHarness(c)
		h.serveWire(map[string]string{ipc.MethodProposalsList: more})
		c.Assert(h.ok("proposal", "list"), qt.Not(qt.Contains), "--after")
	}
}

func TestCredentialCommandsOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	w := h.serveWire(wireReplies())
	budget := "credential set-budget " + wireItem + " --revision 2 "
	matchGolden(c, "wire_credentials.golden", h.wireTranscript(w, []line{
		words("credential list"),
		words("credential list --json"),
		words("credential pause " + wireItem + " --revision 1 --until 2026-12-01T10:00:00+01:00"),
		words("credential pause " + wireItem + " --revision 1 --until tomorrow"),
		words("credential disable " + wireItem + " --revision 0"),
		words("credential disable " + wireItem + " --revision 5"),
		words("credential resume " + wireItem + " --revision 5"),
		words("credential enable " + wireItem + " --revision 5 --retry --json"),
		{stdin: "synthetic-model-key", args: strings.Fields("credential replace-key " + wireItem + " --revision 5")},
		words(budget + "--window 1s"),
		words(budget + "--window 90m --tokens 5000 --max-in-flight 3"),
		words(budget + "--window 0s"),
		words(budget + "--window 1500ms"),
		words(budget + "--window 1h --tokens -1"),
		words(budget + "--window 1h --max-in-flight -1"),
	}))
}

func TestFlowCommandsOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	w := h.serveWire(wireReplies())
	dir := c.TempDir()
	rule, event := filepath.Join(dir, "flow.json"), filepath.Join(dir, "event.json")
	c.Assert(os.WriteFile(rule, []byte(`{"schema":1,"id":"refresh","version":2,"start":"read","permissions":["refresh"],
		"steps":[{"id":"read","op":"refresh"}]}`), 0o600), qt.IsNil)
	c.Assert(os.WriteFile(event, []byte(`{"id":"e-1","evidence_id":"proof-1","connection_id":"source-1","resource":"northwind/guide"}`),
		0o600), qt.IsNil)
	got := h.wireTranscript(w, []line{
		words("flow get refresh"),
		words("flow get refresh 2"),
		words("flow get refresh 0"),
		words("flow get refresh two"),
		words("flow runs refresh"),
		words("flow runs refresh --limit 5"),
		words("flow draft " + rule + " " + event + " --revision 1"),
		words("flow draft " + rule + " " + event + " --key 7a1c0000-3333-4222-8333-444455556666"),
		words("flow activate refresh 1 --revision 1"),
		words("flow activate refresh 1 --revision 0"),
		words("flow shadow refresh 1 " + wireEvidence + " --revision 2"),
		words("flow suggest " + wireTask + " --model example --endpoint https://example.test"),
		words("flow suggest " + wireTask + " --model example"),
		words("flow suggest " + wireTask + " --endpoint https://example.test"),
		words("analyze " + wireTask + " --model example --endpoint https://example.test"),
		words("analyze " + wireTask + " --model example --endpoint https://example.test --mcp " + sourceConnectionID),
		words("analyze " + wireTask + " --model example --endpoint https://example.test --json"),
		words("analyze " + wireTask + " --model example"),
		words("analyze " + wireTask + " --endpoint https://example.test"),
	})
	matchGolden(c, "wire_flows.golden", strings.ReplaceAll(got, dir, "DIR"))

	h = newHarness(c)
	h.serveWire(map[string]string{ipc.MethodAnalyzeNotes: `{"state":"insufficient_evidence"}`})
	c.Assert(h.ok("analyze", wireTask, "--model", "example", "--endpoint", "https://example.test"), qt.Equals, "insufficient_evidence\n")
}

func TestAnalysisRetryOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct{ reply, want string }{
		{
			`{"state":"unavailable","deferred_reason":"credential_busy"}`,
			"unavailable (credential_busy)\n",
		},
		{
			`{"state":"unavailable","deferred_reason":"credential_budget","next_retry_at":"2026-06-03T11:07:00+01:00"}`,
			"unavailable (credential_budget), retry at 2026-06-03T10:07:00Z\n",
		},
	} {
		h := newHarness(c)
		h.serveWire(map[string]string{ipc.MethodAnalyzeNotes: tc.reply})
		got := h.ok("analyze", wireTask, "--model", "example", "--endpoint", "https://example.test")
		c.Assert(got, qt.Equals, tc.want)
	}
}

func TestContextAndReviewCommandsOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	w := h.serveWire(wireReplies())
	const statement = `{"kind":"decision","state":"current","text":"Review on Fridays."}`
	record := "context item record --group " + wireGroup + " "
	padded := statement + strings.Repeat(" ", 16*1024-len(statement))
	predicate := `{"kind":"object_closed","connection_id":"` + sourceConnectionID + `","resource":"` + sourceResource + `","external_id":"42"}`
	set := []string{"review", "set", wireTask, "--at", "2026-12-01T10:00:00+01:00"}
	got := h.wireTranscript(w, []line{
		words("context item list --group " + wireGroup),
		words("context item list --evidence " + wireEvidence + " --after " + wireItem + " --limit 3"),
		{args: []string{"context", "item", "list", "--task", ""}},
		words("context item get " + wireItem),
		words("context item get " + wireItem + " --revision 1"),
		{stdin: statement, args: strings.Fields(record)},
		{stdin: padded, args: strings.Fields(record + "--id " + wireItem + " --revision 1 --observed-at 2026-11-27T10:00:00+01:00")},
		{stdin: padded + " ", args: strings.Fields(record)},
		{stdin: `{"kind":"fact","state":"current","text":"x","mood":1}`, args: strings.Fields(record)},
		{stdin: statement, args: strings.Fields(record + "--observed-at yesterday")},
		{stdin: statement, args: []string{"context", "item", "record", "--id", ""}},
		words(record),
		words("context changes --task " + wireTask),
		words("context changes --group " + wireGroup + " --after 9 --limit 5"),
		{args: []string{"context", "changes", "--task", ""}},
		words("context mark-seen --group " + wireGroup + " 12 14"),
		words("context mark-seen --group " + wireGroup + " twelve"),
		{args: []string{"context", "mark-seen", "--group", "", "12"}},
		words("context preference get group " + wireGroup + " --revision 2"),
		words("context preference set task " + wireTask + " --revision 1 --treatment digest --reason paused --until 2027-01-30T12:00:00Z"),
		words("context preference set source " + sourceConnectionID + " --revision 3 --restore 1"),
		words("context preference set task " + wireTask + " --revision 0 --treatment suppress --until Monday"),
		words("context preference set task " + wireTask + " --treatment surface"),
		words("review list"),
		words("review list --task " + wireTask + " --after " + wireItem + " --limit 2"),
		{args: []string{"review", "list", "--after", ""}},
		{args: set},
		{args: slices.Concat(set, []string{"--revision", "2", "--time-zone", "Europe/Prague", "--alert", "--predicate", predicate})},
		{args: slices.Concat(set, []string{"--predicate", `{"kind":`})},
		words("review set " + wireTask + " --at friday"),
		words("review resolve " + wireTask + " --revision 3"),
		words("review resolve " + wireTask + " --revision 3 --state canceled --json"),
	})
	matchGolden(c, "wire_context.golden", got)
}

const (
	wireBot = `{"id":"` + wireItem + `","revision":4,"name":"work-bot","kind":"telegram","direction":"both","paused":false,
		"audience":{"kind":"organizations","organizations":["` + wireGroup + `","` + wireTask + `"],"personal":true},
		"time_zone":"Europe/Prague","pairing":{"status":"pending","expires_at":"2026-12-01T09:30:00Z"},
		"receive":{"failures":3,"fault":"unauthorized"},"send":{"last_ok_at":"2026-12-01T09:00:00Z","failures":0}}`
	wirePhone = `{"id":"` + wireTask + `","revision":1,"name":"phone","kind":"telegram","direction":"outbound","paused":true,
		"audience":{"kind":"organizations","organizations":["` + wireGroup + `"]},"pairing":{"status":"unpaired"},
		"receive":{"failures":0},"send":{"failures":0}}`
)

func TestChannelCommandsOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	replies := map[string]string{ipc.MethodChannelsList: `{"channels":[` + wireBot + `,` + wirePhone + `]}`}
	w := h.serveWire(replies)
	var got strings.Builder
	got.WriteString(h.wireTranscript(w, []line{words("channel list"), words("channel show work-bot"), words("channel show phone")}))
	for _, answer := range []string{`{"ok":true}`, `{"ok":true,"uncertain":true}`, `{"ok":true,"sent":true}`} {
		tested := newHarness(c)
		core := tested.serveWire(map[string]string{ipc.MethodChannelsList: replies[ipc.MethodChannelsList], ipc.MethodChannelsTest: answer})
		got.WriteString(tested.wireTranscript(core, []line{words("channel test work-bot --deliver")}))
	}
	h.env.Zone = func() (string, error) { return "", errors.New("/etc/localtime is missing") }
	got.WriteString(h.wireTranscript(w, []line{words("channel update phone --quiet 22:00-07:00")}))
	matchGolden(c, "wire_channels.golden", got.String())
}

func TestProviderTokensHaveALimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	w := h.serveWire(wireReplies())
	longest := strings.Repeat("k", ipc.MaxTokenLength)
	h.env.Stdin = strings.NewReader(longest)
	h.ok("source", "set-token", sourceConnectionID)
	c.Assert(strings.Join(w.take(), ""), qt.Contains, `"token":"`+longest+`"`)
	h.env.Stdin = strings.NewReader(longest + "k")
	c.Assert(h.fails("source", "set-token", sourceConnectionID), qt.Contains, "the token is longer than ")
	c.Assert(w.take(), qt.HasLen, 0)

	// The write-only transport bounds the base64 representation.
	profile := strings.Repeat("x", ipc.MaxTokenLength/4*3)
	h.env.Stdin = strings.NewReader(profile)
	h.ok("source", "set-token", "--profile", sourceConnectionID)
	c.Assert(strings.Join(w.take(), ""), qt.Contains, `"profile":true`)
	h.env.Stdin = strings.NewReader(profile + "x")
	c.Assert(h.fails("source", "set-token", "--profile", sourceConnectionID), qt.Contains, "the encoded profile exceeds")
	c.Assert(w.take(), qt.HasLen, 0)

	// The line end of a file is not part of the token it holds.
	file := filepath.Join(c.TempDir(), "token")
	c.Assert(os.WriteFile(file, []byte(longest+"\r\n"), 0o600), qt.IsNil)
	h.ok("source", "set-token", "--token-file", file, sourceConnectionID)
	c.Assert(strings.Join(w.take(), ""), qt.Contains, `"token":"`+longest+`"`)
	c.Assert(os.WriteFile(file, []byte(longest+"k"), 0o600), qt.IsNil)
	c.Assert(h.fails("source", "set-token", "--token-file", file, sourceConnectionID), qt.Contains, "the token is longer than ")
}

// TestQuietHoursAreCheckedWithoutACore: a mistake in the flag is reported
// as such, whether or not a core runs.
func TestQuietHoursAreCheckedWithoutACore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.env.Stdin = strings.NewReader("synthetic-token")
	c.Assert(h.fails("channel", "add", "late", "--kind", "telegram", "--quiet", "22:00"), qt.Contains,
		"--quiet: the quiet hours are written HH:MM-HH:MM")
}

// TestRelationsGetTheGivenID: the ID that --id names, or a new one, is in
// the request, and in the flags that repeat an uncertain command.
func TestRelationsGetTheGivenID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	w := h.serveWire(map[string]string{ipc.MethodTasksAddLink: mutationReply("commit_time", "null")})
	link := []string{"task", "link", "add", "--revision", "1", wireTask, "https://example.test/form"}
	h.ok(slices.Concat(link, []string{"--id", wireItem})...)
	c.Assert(strings.Join(w.take(), ""), qt.Contains, `"id":"`+wireItem+`"`)
	c.Assert(h.fails(slices.Concat(link, []string{"--id", "none"})...), qt.Contains, "--id: ")
	c.Assert(w.take(), qt.HasLen, 0)
}

// TestATargetWithoutACard: the core answers a card for every target it
// has, so an answer without one is an error that names the target.
func TestATargetWithoutACard(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.serveWire(map[string]string{ipc.MethodContextGet: `{}`})
	c.Assert(h.fails("context", "park", "--group", wireGroup, "Ask Sam"), qt.Equals,
		"taskline: the core returned no card for "+strconv.Quote(wireGroup)+"\n")
}

// TestProbesReportALauncherThatDoesNotRun: the probes print a result only
// for a program or an endpoint that answered.
func TestProbesReportALauncherThatDoesNotRun(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	missing := filepath.Join(c.TempDir(), "missing")
	for _, args := range [][]string{
		{"source", "cli-probe", "claude", missing, "--expect-version", "2.1.82"},
		{"source", "mcp-probe", missing, "--directory", c.TempDir()},
		{"source", "mcp-probe-http", "http://example.test/mcp"},
	} {
		c.Check(h.fails(args...), qt.Not(qt.Equals), "", qt.Commentf("%v", args))
		c.Check(h.out.String(), qt.Equals, "", qt.Commentf("%v", args))
	}
}

// TestWireCommandsReportAFailedCall runs each command against a core that
// refuses its method, with a key that is no key, and without a core.
func TestWireCommandsReportAFailedCall(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	refusing := newHarness(c)
	refusing.serveWire(nil)
	absent := newHarness(c)
	flags := []string{"--idempotency-key", "no-key"}
	for _, tc := range []struct {
		stdin, args string
		keyed       bool
	}{
		{args: "source list"},
		{args: "source runs " + sourceConnectionID + " " + sourceResource},
		{args: "source add github example repo:example/project", keyed: true},
		{args: "source refresh " + sourceConnectionID + " " + sourceResource, keyed: true},
		{args: "source schedule " + sourceConnectionID + " " + sourceResource + " --every 1h --revision 0", keyed: true},
		{args: "source set-token " + sourceConnectionID, stdin: "synthetic-source-token"},
		{args: "proposal list"},
		{args: "proposal attach " + captureProposalID + " " + wireTask + " --revision 1 --task-revision 1", keyed: true},
		{args: "proposal dismiss " + captureProposalID + " --revision 1", keyed: true},
		{args: "credential list"},
		{args: "credential add openai Planning", stdin: "synthetic-model-key", keyed: true},
		{args: "credential disable " + wireItem + " --revision 1", keyed: true},
		{args: "flow get refresh"},
		{args: "flow runs refresh"},
		{args: "flow activate refresh 1 --revision 1"},
		{args: "flow suggest " + wireTask + " --model example --endpoint https://example.test"},
		{args: "analyze " + wireTask + " --model example --endpoint https://example.test"},
		{args: "context item list"},
		{args: "context item get " + wireItem},
		{args: "context item record --task " + wireTask, stdin: `{"kind":"fact","state":"current","text":"x"}`, keyed: true},
		{args: "context changes --task " + wireTask},
		{args: "context mark-seen --task " + wireTask + " 1", keyed: true},
		{args: "review list"},
		{args: "review set " + wireTask + " --at 2026-12-01T09:00:00Z", keyed: true},
		{args: "review resolve " + wireTask + " --revision 1", keyed: true},
	} {
		run := func(h *harness, extra ...string) string {
			h.env.Stdin = nil
			if tc.stdin != "" {
				h.env.Stdin = strings.NewReader(tc.stdin)
			}
			return h.fails(slices.Concat(strings.Fields(tc.args), extra)...)
		}
		c.Check(run(refusing), qt.Contains, "no reply for ", qt.Commentf("%s", tc.args))
		c.Check(run(absent), qt.Contains, notRunning, qt.Commentf("%s", tc.args))
		if tc.keyed {
			c.Check(run(refusing, flags...), qt.Contains, "--idempotency-key: ", qt.Commentf("%s", tc.args))
		}
	}
	_, errOut, code := refusing.run("flow", "activate", "refresh", "1", "--revision", "1", "--key", "no-key")
	c.Check(code, qt.Equals, 1)
	c.Check(errOut, qt.Contains, "--idempotency-key: ")
}

// TestSourceListWithoutASource prints no heading of an empty table.
func TestSourceListWithoutASource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.serveWire(map[string]string{
		ipc.MethodSourcesMCP:  `{"status":{"connected":true,"transport":"http","health":"unchecked","policy":{"tools":[]},"notifications":[]}}`,
		ipc.MethodSourcesList: `{"connections":[],"schedules":[]}`,
	})
	c.Assert(h.ok("source", "list"), qt.Not(qt.Contains), "PROVIDER")
}

// TestFlowFileOfExactlyTheLimit is read; one more byte is too much.
func TestFlowFileOfExactlyTheLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	h.serveWire(wireReplies())
	dir := c.TempDir()
	event := filepath.Join(dir, "event.json")
	c.Assert(os.WriteFile(event, []byte(`{"id":"e-1","evidence_id":"proof-1","connection_id":"source-1","resource":"northwind/guide"}`),
		0o600), qt.IsNil)
	rule := `{"schema":1,"id":"refresh","version":2,"start":"read","permissions":["refresh"],"steps":[{"id":"read","op":"refresh"}]}`
	draft := func(size int) (string, string, int) {
		path := filepath.Join(dir, strconv.Itoa(size)+".json")
		c.Assert(os.WriteFile(path, []byte(rule+strings.Repeat(" ", size-len(rule))), 0o600), qt.IsNil)
		return h.run("flow", "draft", path, event, "--revision", "1")
	}
	_, errOut, code := draft(flows.MaxFileBytes)
	c.Assert(code, qt.Equals, 0, qt.Commentf("%s", errOut))
	_, errOut, code = draft(flows.MaxFileBytes + 1)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "the flow input is too large")
}

func TestSourceListDistinguishesUnfinishedProcessing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	schedule := scheduleJSON(`,"last_complete_at":"2026-12-01T10:00:00Z","progress":{"pending_interpretation":2,"blocked":1,"deferred":1}`)
	h.serveWire(map[string]string{
		ipc.MethodSourcesMCP:  `{"status":{"connected":true,"transport":"http","health":"unchecked","policy":{"tools":[]},"notifications":[]}}`,
		ipc.MethodSourcesList: `{"connections":[],"schedules":[` + schedule + `]}`,
	})
	got := h.ok("source", "list")
	for _, want := range []string{
		"last check 2026-12-01T10:00:00Z", "interpreted never", "reconciled never",
		"awaiting interpretation 2", "blocked 1", "deferred 1",
	} {
		c.Assert(got, qt.Contains, want)
	}
}

func TestTaskAssistanceUsesExplicitMode(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	const reply = `{"guide":{"items":[{"field":"link","collected":false}],"revision":1},"scopes":[],"requested":0,"incomplete":false}`
	w := h.serveWire(map[string]string{ipc.MethodCollectItems: reply, ipc.MethodTasksAssist: reply})
	c.Assert(h.ok("task", "assist", wireTask), qt.Contains, "link")
	c.Assert(strings.Join(w.take(), ""), qt.Contains, ipc.MethodCollectItems)
	for _, mode := range []string{"remind", "gather"} {
		c.Assert(h.ok("task", "assist", wireTask, mode), qt.Contains, "link")
		c.Assert(strings.Join(w.take(), ""), qt.Contains, mode)
	}
	c.Assert(h.fails("task", "assist", wireTask, "auto"), qt.Contains, "choose remind or gather")
}
