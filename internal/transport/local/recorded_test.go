package local_test

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

var update = flag.Bool("update", false, "rewrite the golden transcripts in testdata")

// recorder is a command layer that answers with fixed values, or with
// fail, and records each command as the transport built it.
type recorder struct {
	*fakeService
	c     *qt.C
	calls []string
	fail  error
	// unstored is the answer of the store for source tokens.
	unstored error
}

var errRefused = errors.New("the command layer refused")

func (r *recorder) note(name string, args ...any) {
	line := []string{"  " + name}
	for _, a := range args {
		line = append(line, fmt.Sprintf("%+v", a))
	}
	r.calls = append(r.calls, strings.Join(line, " "))
}

func (r *recorder) done(name string, cmd any) (application.MutationResult, error) {
	r.note(name, cmd)
	if r.fail != nil {
		return application.MutationResult{}, r.fail
	}
	return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: name, CommitSeq: 7}, nil
}

func (r *recorder) AddSource(_ context.Context, _ application.Actor, cmd application.AddSource) (application.MutationResult, error) {
	return r.done("AddSource", cmd)
}

func (r *recorder) MCPSource(ctx context.Context, a application.Actor, ws domain.WorkspaceID,
	id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	return r.GetSourceConnection(ctx, a, ws, id)
}

func (r *recorder) GetSourceConnection(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID, id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	r.note("GetSourceConnection", ws, id)
	source, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID: id, WorkspaceID: ws, Provider: "github", Account: "example", Resources: []string{"repo:example/project"},
		AccessProfile: mustParse(r.c, recordedID, domain.ParseSourceAccessProfileID), At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		By: mustParse(r.c, ownerID, domain.ParsePrincipalID),
	})
	r.c.Assert(err, qt.IsNil)
	return source, r.fail
}

func (r *recorder) SourceMetrics(_ context.Context, _ application.Actor, ws domain.WorkspaceID) (application.ReviewMetrics, error) {
	r.note("SourceMetrics", ws)
	return application.ReviewMetrics{
		Accepted: 2, AnalysisAttempts: 1, AnalysisCharged: 31, UnmeasuredAttempts: 1,
		AnalysisUsage: application.AttemptBreakdown{Estimated: 1, EstimatedTokens: 31},
	}, r.fail
}

func (r *recorder) ListSourceOverview(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID,
) (application.SourceOverview, error) {
	r.note("ListSourceOverview", ws)
	return application.SourceOverview{Scopes: make([]application.SourceScope, 1)}, r.fail
}

func (r *recorder) ListSourceRuns(
	_ context.Context, _ application.Actor, q application.ListSourceRuns,
) ([]application.SourceRun, error) {
	r.note("ListSourceRuns", q)
	return make([]application.SourceRun, 1), r.fail
}

func (r *recorder) ScheduleSource(
	_ context.Context, _ application.Actor, cmd application.ScheduleSource,
) (application.MutationResult, error) {
	return r.done("ScheduleSource", cmd)
}

func (r *recorder) RefreshSource(
	_ context.Context, _ application.Actor, cmd application.RefreshSource,
) (application.MutationResult, error) {
	return r.done("RefreshSource", cmd)
}

func (r *recorder) ListProposals(
	_ context.Context, _ application.Actor, q application.ListProposals,
) (application.ProposalPage, error) {
	r.note("ListProposals", q)
	return application.ProposalPage{More: true}, r.fail
}

func (r *recorder) AcceptProposal(
	_ context.Context, _ application.Actor, cmd application.AcceptProposal,
) (application.MutationResult, error) {
	return r.done("AcceptProposal", cmd)
}

func (r *recorder) AttachProposal(
	_ context.Context, _ application.Actor, cmd application.AttachProposal,
) (application.MutationResult, error) {
	return r.done("AttachProposal", cmd)
}

func (r *recorder) DismissProposal(
	_ context.Context, _ application.Actor, cmd application.DismissProposal,
) (application.MutationResult, error) {
	return r.done("DismissProposal", cmd)
}

func (r *recorder) MergeTasks(_ context.Context, _ application.Actor, cmd application.ChangeTaskIdentity,
) (application.MutationResult, error) {
	return r.done("MergeTasks", cmd)
}

func (r *recorder) SplitTasks(_ context.Context, _ application.Actor, cmd application.ChangeTaskIdentity,
) (application.MutationResult, error) {
	return r.done("SplitTasks", cmd)
}

func (r *recorder) AssociateProposals(
	_ context.Context, _ application.Actor, cmd application.AssociateProposals,
) (application.MutationResult, error) {
	return r.done("AssociateProposals", cmd)
}

func (r *recorder) SeparateProposal(
	_ context.Context, _ application.Actor, cmd application.SeparateProposal,
) (application.MutationResult, error) {
	return r.done("SeparateProposal", cmd)
}

func (r *recorder) ListCredentials(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID,
) ([]application.CredentialStatus, error) {
	r.note("ListCredentials", ws)
	return nil, r.fail
}

func (r *recorder) AddCredential(
	_ context.Context, _ application.Actor, cmd application.AddCredential,
) (application.MutationResult, error) {
	return r.done("AddCredential", cmd)
}

func (r *recorder) ReplaceCredentialSecret(
	_ context.Context, _ application.Actor, cmd application.ReplaceCredentialSecret,
) (application.MutationResult, error) {
	return r.done("ReplaceCredentialSecret", cmd)
}

func (r *recorder) PauseCredential(
	_ context.Context, _ application.Actor, cmd application.ChangeCredential,
) (application.MutationResult, error) {
	return r.done("PauseCredential", cmd)
}

func (r *recorder) ResumeCredential(
	_ context.Context, _ application.Actor, cmd application.ChangeCredential,
) (application.MutationResult, error) {
	return r.done("ResumeCredential", cmd)
}

func (r *recorder) DisableCredential(
	_ context.Context, _ application.Actor, cmd application.ChangeCredential,
) (application.MutationResult, error) {
	return r.done("DisableCredential", cmd)
}

func (r *recorder) EnableCredential(
	_ context.Context, _ application.Actor, cmd application.ChangeCredential,
) (application.MutationResult, error) {
	return r.done("EnableCredential", cmd)
}

func (r *recorder) RetryCredential(
	_ context.Context, _ application.Actor, cmd application.ChangeCredential,
) (application.MutationResult, error) {
	return r.done("RetryCredential", cmd)
}

func (r *recorder) DeleteCredential(
	_ context.Context, _ application.Actor, cmd application.ChangeCredential,
) (application.MutationResult, error) {
	return r.done("DeleteCredential", cmd)
}

func (r *recorder) SetCredentialBudget(
	_ context.Context, _ application.Actor, cmd application.SetCredentialBudget,
) (application.MutationResult, error) {
	return r.done("SetCredentialBudget", cmd)
}

func (r *recorder) DefineFlow(
	_ context.Context, _ application.Actor, cmd application.FlowCommand, definition string, fixture flows.Event,
) (application.MutationResult, error) {
	r.note("definition", definition, fixture)
	return r.done("DefineFlow", cmd)
}

func (r *recorder) ShadowFlow(
	_ context.Context, _ application.Actor, cmd application.FlowCommand, evidence domain.EvidenceID,
) (application.MutationResult, error) {
	r.note("evidence", evidence)
	return r.done("ShadowFlow", cmd)
}

func (r *recorder) ActivateFlow(
	_ context.Context, _ application.Actor, cmd application.FlowCommand,
) (application.MutationResult, error) {
	return r.done("ActivateFlow", cmd)
}

func (r *recorder) GetFlow(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID, id string, version int64,
) (application.FlowEntity, error) {
	r.note("GetFlow", ws, id, version)
	return application.FlowEntity{FlowID: id, Revision: 2, Latest: 3, Active: version}, r.fail
}

func (r *recorder) ListFlowEvaluations(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID, id string, limit int,
) ([]application.FlowEvaluation, error) {
	r.note("ListFlowEvaluations", ws, id, limit)
	return []application.FlowEvaluation{{FlowID: id, Version: 3}}, r.fail
}

func (r *recorder) ListReviews(_ context.Context, _ application.Actor, q application.ListReviews) (application.ReviewPage, error) {
	r.note("ListReviews", q)
	return application.ReviewPage{Reviews: []application.ReviewView{{State: domain.ReviewWaiting, Alert: true}}, More: true}, r.fail
}

func (r *recorder) SetReview(_ context.Context, _ application.Actor, cmd application.SetReview) (application.MutationResult, error) {
	return r.done("SetReview", cmd)
}

func (r *recorder) ResolveReview(
	_ context.Context, _ application.Actor, cmd application.ResolveReview,
) (application.MutationResult, error) {
	return r.done("ResolveReview", cmd)
}

func (r *recorder) RecordContextItem(
	_ context.Context, _ application.Actor, cmd application.RecordContextItem,
) (application.MutationResult, error) {
	return r.done("RecordContextItem", cmd)
}

func (r *recorder) GetContextItem(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID, id domain.ContextItemID, revision domain.Revision,
) (application.ContextItemView, error) {
	r.note("GetContextItem", ws, id, revision)
	return application.ContextItemView{Verification: application.ContextVerificationDue}, r.fail
}

func (r *recorder) ListContextItems(
	_ context.Context, _ application.Actor, q application.ListContextItems,
) (application.ContextItemPage, error) {
	r.note("ListContextItems", q)
	return application.ContextItemPage{Items: make([]application.ContextItemView, 1), More: true}, r.fail
}

func (r *recorder) ListContextChanges(
	_ context.Context, _ application.Actor, q application.ContextChangeQuery,
) (application.ContextChangePage, error) {
	r.note("ListContextChanges", q)
	evidence := mustParse(r.c, recordedID, domain.ParseEvidenceID)
	return application.ContextChangePage{More: true, CoverageIncomplete: true, Changes: []application.ContextChangeView{
		{Change: application.ContextChange{Sequence: 4}},
		{
			Change:    application.ContextChange{Sequence: 5, Source: domain.EvidenceRef{Evidence: evidence, Revision: 2}},
			SourceURL: "https://example.test/5",
		},
	}}, r.fail
}

func (r *recorder) MarkContextSeen(
	_ context.Context, _ application.Actor, cmd application.MarkContextSeen,
) (application.MutationResult, error) {
	return r.done("MarkContextSeen", cmd)
}

func (r *recorder) AnalyzeNotes(_ context.Context, _ application.Actor, q application.RouteTasks) (ipc.AnalysisResult, error) {
	r.note("AnalyzeNotes", q)
	return ipc.AnalysisResult{State: ipc.AnalysisExcerpt, Excerpt: "Due Friday"}, r.fail
}

func (r *recorder) SuggestFlow(_ context.Context, _ application.Actor, q application.RouteTasks) (ipc.FlowSuggestion, error) {
	r.note("SuggestFlow", q)
	return ipc.FlowSuggestion{Failure: ipc.AnalysisUnavailable}, r.fail
}

func (r *recorder) Put(_ context.Context, ref string, value []byte) error {
	r.note("Put", ref, string(value))
	return r.unstored
}

const recordedID = "cccccccc-0000-4000-8000-000000000001"

// exchange is a method with the members of its params after the workspace.
type exchange struct{ method, params string }

// transcript calls each method and returns the requests, the commands they
// became and the answers.
func (r *recorder) transcript(s *local.Server, calls []exchange) string {
	r.c.Helper()
	p := connect(r.c, s)
	p.hello()
	var out strings.Builder
	for i, x := range calls {
		params := `{"workspace_id":"` + wsID + `"` + x.params + `}`
		if strings.HasPrefix(x.params, "{") {
			params = x.params
		}
		compact := jsontext.Value(params)
		r.c.Assert(compact.Compact(), qt.IsNil, qt.Commentf("%s", params))
		r.calls = nil
		p.send(`{"jsonrpc":"2.0","id":` + strconv.Itoa(i+2) + `,"method":"` + x.method + `","params":` + string(compact) + `}`)
		answer := p.recv()
		out.WriteString("> " + x.method + " " + string(compact) + "\n")
		for _, call := range r.calls {
			out.WriteString(call + "\n")
		}
		if e := answer.Error; e != nil {
			fields, err := json.Marshal(e.Data.Fields)
			r.c.Assert(err, qt.IsNil)
			// encoding/json/v2 picks one of two verbs at random in each
			// process, so that nothing depends on its messages.
			message := strings.ReplaceAll(e.Message, "unable to unmarshal", "cannot unmarshal")
			out.WriteString("< " + string(e.Data.Code) + ": " + message + " " + string(fields) + "\n\n")
			continue
		}
		out.WriteString("< " + string(answer.Result) + "\n\n")
	}
	return out.String()
}

func matchGolden(c *qt.C, name, got string) {
	c.Helper()
	dir, err := os.OpenRoot("testdata")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(dir.Close(), qt.IsNil) })
	if *update {
		c.Assert(dir.WriteFile(name, []byte(got), 0o600), qt.IsNil)
		return
	}
	want, err := dir.ReadFile(name)
	c.Assert(err, qt.IsNil, qt.Commentf("run the test with -update to create %s", name))
	c.Assert(got, qt.Equals, string(want), qt.Commentf("rerun with -update if the difference from %s is intended", name))
}

const (
	withKey      = `,"idempotency_key":"` + keyA + `"`
	withChange   = withKey + `,"id":"` + recordedID + `","expected_revision":3`
	withSource   = `,"connection_id":"` + recordedID + `","resource":"repo:example/project"`
	withTask     = `,"task_id":"` + taskA + `"`
	withReview   = withKey + withTask + `,"expected_revision":2`
	badWorkspace = `{"workspace_id":"none"}`
	unknown      = `,"surprise":1`
)

func scheduleParams(every string) string {
	return withKey + withSource + `,"expected_revision":0,"schedule":{"kind":"interval","every_seconds":` + every +
		`,"adaptive_min_seconds":60,"adaptive_max_seconds":7200},"capability":"delta","jitter_seconds":30,"enabled":true`
}

func flowChange(member string) string {
	return `{"change":{"workspace_id":"` + wsID + `"` + withKey + `,"flow_id":"refresh","version":3,"expected_revision":2}` + member + `}`
}

// succeeding holds each method once with params that reach the command
// layer.
func succeeding() []exchange {
	model := `"model":"example","endpoint":"https://example.test/v1"`
	return []exchange{
		{ipc.MethodSourcesList, ""},
		{ipc.MethodSourcesMetrics, ""},
		{ipc.MethodSourcesMCP, `,"connection_id":"` + recordedID + `","action":"status"`},
		{ipc.MethodSourcesRuns, withSource},
		{ipc.MethodSourcesSetSchedule, scheduleParams("3600")},
		{ipc.MethodSourcesRefresh, withKey + withSource},
		{ipc.MethodSourcesAdd, withKey + `,"provider":"github","account":"example","resources":["a","b"],"engine":"api","host":"local",
			"capabilities":["search","delta"],"organization_id":"` + recordedID + `"`},
		{ipc.MethodSourcesSetToken, `,"connection_id":"` + recordedID + `","token":"synthetic-token"`},
		{ipc.MethodProposalsList, `,"states":["pending"],"after_id":"` + recordedID + `","limit":50`},
		{ipc.MethodProposalsAccept, withChange + withTask},
		{ipc.MethodProposalsAttach, withChange + withTask + `,"expected_task_revision":5`},
		{ipc.MethodProposalsDismiss, withChange},
		{ipc.MethodProposalsAssociate, withChange + `,"anchor_id":"` + recordedID + `","anchor_revision":6`},
		{ipc.MethodProposalsSeparate, withChange},
		{ipc.MethodCredentialsList, ""},
		{ipc.MethodCredentialsAdd, withKey + `,"name":"Planning","provider":"openai","priority":2,"models":["example"],
			"endpoints":["https://example.test/v1"],"secret":"synthetic-key","organization_id":"` + recordedID + `"`},
		{ipc.MethodCredentialsReplaceSecret, withChange + `,"secret":"synthetic-key"`},
		{ipc.MethodCredentialsPause, withChange + `,"until":"2026-12-01T09:00:00Z"`},
		{ipc.MethodCredentialsResume, withChange},
		{ipc.MethodCredentialsDisable, withChange},
		{ipc.MethodCredentialsEnable, withChange + `,"retry":true`},
		{ipc.MethodCredentialsRetry, withChange},
		{ipc.MethodCredentialsDelete, withChange},
		{ipc.MethodCredentialsSetBudget, withChange + `,"window_seconds":60,"window_tokens":5000,"max_in_flight":3`},
		{ipc.MethodFlowsDefine, flowChange(`,"definition":"{}","fixture":{"id":"e-1"}`)},
		{ipc.MethodFlowsShadow, flowChange(`,"evidence_id":"` + recordedID + `"`)},
		{ipc.MethodFlowsActivate, withKey + `,"flow_id":"refresh","version":3,"expected_revision":2`},
		{ipc.MethodFlowsGet, `,"flow_id":"refresh","version":3`},
		{ipc.MethodFlowsRuns, `,"flow_id":"refresh","limit":5`},
		{ipc.MethodFlowsSuggest, `,"task_ids":["` + taskA + `"],` + model},
		{ipc.MethodAnalyzeNotes, `,"task_ids":["` + taskA + `"],` + model},
		{ipc.MethodAnalyzeNotes, `,"task_ids":["` + taskA + `"],"reanalysis":"model_changed",` + model},
		{ipc.MethodTasksMerge, withChange + `,"member_id":"` + taskA + `","member_revision":1,"member_plan":"plan","keep_canonical":true`},
		{ipc.MethodTasksSplit, withChange + `,"member_id":"` + taskA + `","member_revision":2`},
		{ipc.MethodReviewsList, withTask + `,"after_id":"` + recordedID + `","limit":2`},
		{ipc.MethodReviewsSet, withReview + `,"review_at":"2026-12-01T09:00:00Z","time_zone":"UTC","alert":true`},
		{ipc.MethodReviewsResolve, withReview + `,"state":"satisfied"`},
		{ipc.MethodContextItemsGet, `,"id":"` + recordedID + `","revision":2`},
		{ipc.MethodContextItemsList, `,"evidence_id":"` + recordedID + `","after_id":"` + recordedID + `","limit":2`},
		{ipc.MethodContextItemsRecord, withKey + withTask + `,"expected_revision":1,"observed_at":"2026-12-01T09:00:00Z",
			"statement":{"kind":"fact","state":"current","text":"Due Friday","evidence":[{"evidence_id":"` + recordedID + `","revision":2}]}`},
		{ipc.MethodAttentionGet, `,"scope":"task","subject_id":"` + recordedID + `"`},
		{ipc.MethodAttentionSet, withKey + `,"scope":"group","subject_id":"` + recordedID + `","expected_revision":0,"treatment":"digest"`},
		{ipc.MethodContextChanges, withTask + `,"after":3,"limit":5`},
		{ipc.MethodContextFeedback, withKey + withTask + `,"change_ids":[4,5],"action":"suppress"`},
		{ipc.MethodContextMarkSeen, withKey + withTask + `,"change_ids":[4,5]`},
	}
}

func recorded(c *qt.C, adjust func(*local.Config)) (*recorder, *local.Server) {
	c.Helper()
	r := &recorder{fakeService: newFake(c), c: c}
	return r, newServerWith(c, r, func(cfg *local.Config) {
		cfg.Analysis, cfg.SourceTokens = r, r
		adjust(cfg)
	})
}

// TestRequestsBecomeCommands calls each method of the sources, proposals,
// credentials, flows, reviews and context items. The transcript shows the
// command that the params became and the answer.
func TestRequestsBecomeCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	calls := slices.Concat(succeeding(), []exchange{
		{ipc.MethodAnalyzeNotes, `,"task_ids":[],"model":"example","endpoint":"https://example.test",
			"proposal_id":"` + recordedID + `","proposal_revision":1,"evidence_revision":2`},
		{ipc.MethodContextItemsRecord, withKey + withTask + `,
			"statement":{"kind":"decision","state":"current","text":"Keep the task open","keep_field":"status","task_revision":4,
			"evidence":[{"evidence_id":"` + recordedID + `","revision":2}]}`},
		{ipc.MethodSourcesRuns, withSource + `,"limit":2`},
		{ipc.MethodSourcesSetSchedule, scheduleParams("0")},
		{ipc.MethodSourcesSetSchedule, scheduleParams("315360000")},
		{ipc.MethodProposalsList, ""},
		{ipc.MethodProposalsList, `,"attention":"review","related_to":"` + recordedID + `","limit":20`},
		{ipc.MethodProposalsList, `,"limit":1`},
		{ipc.MethodProposalsAccept, withChange + `,"group_id":"` + recordedID + `"`},
		{ipc.MethodReviewsSet, withReview + `,"review_at":"2026-12-01T09:00:00Z","time_zone":"UTC","predicate":{"kind":"object_closed",
			"connection_id":"` + recordedID + `","resource":"repo:example/project","external_id":"42"}`},
	})
	matchGolden(c, "commands.golden", r.transcript(s, calls))
}

// TestRequestsThatNeverReachACommand sends params that the transport
// refuses. Every defect of a request is reported, and no command runs.
func TestRequestsThatNeverReachACommand(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	calls := make([]exchange, 0, 2*len(succeeding()))
	for _, x := range succeeding() {
		if x.method != ipc.MethodCredentialsList && x.method != ipc.MethodSourcesList && x.method != ipc.MethodSourcesMetrics {
			calls = append(calls, exchange{x.method, badWorkspace})
		}
		calls = append(calls, exchange{x.method, unknown})
	}
	model := func(name, endpoint string) string {
		return `,"task_ids":["` + taskA + `"],"model":"` + name + `","endpoint":"` + endpoint + `"`
	}
	calls = append(calls,
		exchange{ipc.MethodSourcesSetSchedule, scheduleParams("-1")},
		exchange{ipc.MethodSourcesSetSchedule, scheduleParams("315360001")},
		exchange{ipc.MethodSourcesSetSchedule, strings.Replace(scheduleParams("60"), `"expected_revision":0`, `"expected_revision":-1`, 1)},
		exchange{ipc.MethodSourcesSetToken, `,"connection_id":"` + recordedID + `","token":""`},
		exchange{ipc.MethodProposalsList, `,"limit":51`},
		exchange{ipc.MethodProposalsList, `,"limit":-1`},
		exchange{ipc.MethodAnalyzeNotes, model("", "https://example.test")},
		exchange{ipc.MethodAnalyzeNotes, model("example", "https://example.test") + `,"reanalysis":"unlimited"`},
		exchange{ipc.MethodFlowsSuggest, model("example", "https://example.test") + `,"reanalysis":"review"`},
		exchange{ipc.MethodAnalyzeNotes, model("  ", "https://example.test")},
		exchange{ipc.MethodAnalyzeNotes, strings.Replace(model("example", "https://example.test"), taskA, "none", 1)},
	)
	for _, endpoint := range []string{
		"http://example.test", "https://user@example.test", "https:///v1", "https://example.test?", "https://example.test?key=1",
		"https://example.test#v1", "https:example.test", "https://example.test/%zz",
	} {
		calls = append(calls, exchange{ipc.MethodAnalyzeNotes, model("example", endpoint)})
	}
	calls = append(calls, exchange{ipc.MethodCredentialsAdd, withKey + `,"name":"Planning","provider":"openai",
		"endpoints":["http://example.test"],"secret":"synthetic-key"`})
	got := r.transcript(s, calls)
	c.Assert(got, qt.Not(qt.Contains), "\n  ", qt.Commentf("no command runs"))
	matchGolden(c, "refused.golden", got)
}

// TestRecordedFailuresAnswerNoResult: a failure of the command layer is
// the answer of every method, whatever else the command layer returned.
func TestRecordedFailuresAnswerNoResult(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	r.fail = errRefused
	for block := range strings.SplitSeq(strings.TrimSpace(r.transcript(s, succeeding())), "\n\n") {
		c.Check(block, qt.Contains, "\n< internal: ")
	}
}

// TestRequestLimits: the largest accepted note selection, model name and
// evidence list, and the first refused ones.
func TestRequestLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	repeat := func(s string, n int) string { return strings.TrimSuffix(strings.Repeat(s+",", n), ",") }
	analyze := func(tasks, model int) exchange {
		return exchange{ipc.MethodAnalyzeNotes, `,"task_ids":[` + repeat(`"`+taskA+`"`, tasks) + `],"model":"` + strings.Repeat("m", model) +
			`","endpoint":"https://example.test"`}
	}
	record := func(refs int) exchange {
		return exchange{ipc.MethodContextItemsRecord, withKey + withTask + `,"statement":{"kind":"fact","state":"current","text":"x",
			"evidence":[` + repeat(`{"evidence_id":"`+recordedID+`","revision":1}`, refs) + `]}`}
	}
	for _, tc := range []struct {
		call exchange
		ok   bool
	}{
		{analyze(12, domain.MaxModelLength), true},
		{analyze(13, 1), false},
		{analyze(1, domain.MaxModelLength+1), false},
		{record(domain.MaxContextEvidence), true},
		{record(domain.MaxContextEvidence + 1), false},
	} {
		got := r.transcript(s, []exchange{tc.call})
		c.Check(strings.Contains(got, "\n< {"), qt.Equals, tc.ok, qt.Commentf("%.200s", got))
		c.Check(len(r.calls) == 1, qt.Equals, tc.ok)
	}
}

// TestAServerWithoutOptionalParts answers that analysis is unavailable and
// that there is no store for a source token.
func TestAServerWithoutOptionalParts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(cfg *local.Config) { cfg.Analysis, cfg.SourceTokens = nil, nil })
	calls := slices.DeleteFunc(succeeding(), func(x exchange) bool {
		return x.method != ipc.MethodAnalyzeNotes && x.method != ipc.MethodFlowsSuggest && x.method != ipc.MethodSourcesSetToken
	})
	matchGolden(c, "without_parts.golden", r.transcript(s, calls))
}

// TestStoredKeysReportASecretStoreFailure: the answer says that the key
// was not saved, and neither it nor the log holds the key.
func TestStoredKeysReportASecretStoreFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	logs := &logRecorder{}
	r, s := recorded(c, func(cfg *local.Config) { cfg.Logger = logs.logger() })
	r.fail = application.ErrCredentialSecrets
	got := r.transcript(s, []exchange{{ipc.MethodCredentialsReplaceSecret, withChange + `,"secret":"synthetic-key"`}})
	c.Assert(got, qt.Contains, "could not save the inference key")
	c.Assert(logs.find("inference secret store call failed"), qt.HasLen, 1)

	r.fail, r.unstored = nil, errRefused
	got = r.transcript(s, []exchange{{ipc.MethodSourcesSetToken, `,"connection_id":"` + recordedID + `","token":"synthetic-token"`}})
	c.Assert(got, qt.Contains, "could not save the source token")
	c.Assert(logs.find("source secret store call failed"), qt.HasLen, 1)
}

func (r *recorder) RecordContextFeedback(
	_ context.Context, _ application.Actor, cmd application.ContextFeedback,
) (application.MutationResult, error) {
	return r.done("RecordContextFeedback", cmd)
}

func TestLocalProfileUsesASeparateSecret(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	profile := `{"account":"example","provider":"github","resource":"repo:example/project","endpoint":"https://example.test",` +
		`"tool":"read","definition_sha256":"` + strings.Repeat("a", 64) + `"}`
	encoded := base64.RawStdEncoding.EncodeToString([]byte(profile))
	params := `,"connection_id":"` + recordedID + `","profile":true,"token":"` + encoded + `"`
	got := r.transcript(s, []exchange{{ipc.MethodSourcesSetToken, params}})
	c.Assert(got, qt.Contains, recordedID+"/profile "+profile)
	c.Assert(got, qt.Not(qt.Contains), recordedID+" "+encoded)
}

func TestSourceCountersCannotBeMixedWithAGatherQuery(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	got := r.transcript(s, []exchange{
		{ipc.MethodSourcesList, `,"include_metrics":true`},
		{ipc.MethodSourcesList, `,"include_metrics":true,"gather_task_id":"` + taskA + `"`},
	})
	c.Assert(got, qt.Contains, `"metrics":{"pending":0,"accepted":2`)
	c.Assert(got, qt.Contains, "review metrics apply to the entire workspace")
	c.Assert(r.calls, qt.HasLen, 0)
}

func TestOnlyOneExplicitContextCanAccompanyAProposal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	const model = `,"model":"example","endpoint":"https://example.test"`
	const proposal = `,"proposal_id":"` + recordedID + `","proposal_revision":1,"evidence_revision":1`
	const one = `,"task_ids":["` + taskA + `"]`
	const none = `,"task_ids":[]`
	const revision = `,"context_revision":1`
	valid := one + model + proposal + revision
	got := r.transcript(s, []exchange{{ipc.MethodAnalyzeNotes, valid}})
	c.Assert(got, qt.Contains, "EvidenceRevision:1 ContextRevision:1")
	bad := []exchange{
		{ipc.MethodFlowsSuggest, valid},
		{ipc.MethodAnalyzeNotes, one + model + proposal},
		{ipc.MethodAnalyzeNotes, none + model + proposal + revision},
		{ipc.MethodAnalyzeNotes, none + model + proposal + `,"context_revision":-1`},
		{ipc.MethodAnalyzeNotes, one + model + revision},
		{ipc.MethodAnalyzeNotes, one + model + `,"evidence_revision":1`},
		{ipc.MethodAnalyzeNotes, one + model + `,"proposal_revision":1`},
		{ipc.MethodAnalyzeNotes, strings.Replace(valid, recordedID, "invalid", 1)},
		{ipc.MethodAnalyzeNotes, strings.Replace(valid, `"proposal_revision":1`, `"proposal_revision":0`, 1)},
		{ipc.MethodAnalyzeNotes, strings.Replace(valid, `"evidence_revision":1`, `"evidence_revision":0`, 1)},
		{ipc.MethodAnalyzeNotes, strings.Replace(valid, taskA, taskA+`","`+recordedID, 1)},
	}
	got = r.transcript(s, bad)
	c.Assert(got, qt.Not(qt.Contains), "\n  ", qt.Commentf("invalid selections never reach analysis"))
}

func (r *recorder) Attention(_ context.Context, _ application.Actor, q application.AttentionQuery) (*application.AttentionRule, error) {
	r.note("Attention", q)
	return nil, r.fail
}

func (r *recorder) SetAttention(_ context.Context, _ application.Actor, cmd application.SetAttention) (application.MutationResult, error) {
	return r.done("SetAttention", cmd)
}
