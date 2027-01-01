package ipc_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

var update = flag.Bool("update", false, "rewrite api/ipc/v1/protocol.schema.json and api/ipc/v1/fixtures from the Go types")

const schemaPath = "../../../../api/ipc/v1/protocol.schema.json"

// method pairs a method with the Go types of its params and result.
type method struct {
	name           string
	params, result reflect.Type
}

// control reports whether a method belongs to no version: hello and drain.
func control(name string) bool { return name == ipc.MethodHello || name == ipc.MethodDrain }

func methods() []method {
	return []method{
		{ipc.MethodHello, reflect.TypeFor[ipc.HelloParams](), reflect.TypeFor[ipc.HelloResult]()},
		{ipc.MethodDrain, reflect.TypeFor[ipc.DrainParams](), reflect.TypeFor[ipc.DrainResult]()},
		{ipc.MethodTasksCreate, reflect.TypeFor[ipc.CreateTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksUpdate, reflect.TypeFor[ipc.UpdateTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksList, reflect.TypeFor[ipc.ListTasksParams](), reflect.TypeFor[ipc.ListTasksResult]()},
		{ipc.MethodTasksGet, reflect.TypeFor[ipc.GetTaskParams](), reflect.TypeFor[ipc.TaskDetail]()},
		{ipc.MethodTasksSearch, reflect.TypeFor[ipc.SearchTasksParams](), reflect.TypeFor[ipc.SearchTasksResult]()},
		{ipc.MethodTasksComplete, reflect.TypeFor[ipc.CompleteTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksCancel, reflect.TypeFor[ipc.ChangeTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksReopen, reflect.TypeFor[ipc.ReopenTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksSetStatus, reflect.TypeFor[ipc.SetTaskStatusParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksArchive, reflect.TypeFor[ipc.ChangeTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksUnarchive, reflect.TypeFor[ipc.ChangeTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksDelete, reflect.TypeFor[ipc.ChangeTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksRestore, reflect.TypeFor[ipc.ChangeTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksMove, reflect.TypeFor[ipc.MoveTaskParams](), reflect.TypeFor[ipc.MutationResult]()},

		{ipc.MethodTasksMerge, reflect.TypeFor[ipc.TaskIdentityParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksSplit, reflect.TypeFor[ipc.TaskIdentityParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksAssignOrganization, reflect.TypeFor[ipc.AssignTaskOrganizationParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodClientsRegister, reflect.TypeFor[ipc.RegisterClientParams](), reflect.TypeFor[ipc.IssuedClient]()},
		{ipc.MethodClientsList, reflect.TypeFor[ipc.ListClientsParams](), reflect.TypeFor[ipc.ListClientsResult]()},
		{ipc.MethodClientsSetScopes, reflect.TypeFor[ipc.SetClientScopesParams](), reflect.TypeFor[ipc.Client]()},
		{ipc.MethodClientsRotate, reflect.TypeFor[ipc.ClientParams](), reflect.TypeFor[ipc.IssuedClient]()},
		{ipc.MethodClientsRevoke, reflect.TypeFor[ipc.ClientParams](), reflect.TypeFor[ipc.RevokedClient]()},
		{ipc.MethodChangesList, reflect.TypeFor[ipc.ListChangesParams](), reflect.TypeFor[ipc.ListChangesResult]()},
		{ipc.MethodChangesSubscribe, reflect.TypeFor[ipc.SubscribeChangesParams](), reflect.TypeFor[ipc.SubscribeChangesResult]()},
		{ipc.MethodReplicaStatus, reflect.TypeFor[ipc.ReplicaParams](), reflect.TypeFor[ipc.ReplicaStatus]()},
		{ipc.MethodReplicaResolve, reflect.TypeFor[ipc.Resolution](), reflect.TypeFor[ipc.ReplicaStatus]()},
		{ipc.MethodAgentsManage, reflect.TypeFor[ipc.AgentParams](), reflect.TypeFor[ipc.AgentResult]()},
		{ipc.MethodOrganizationsCreate, reflect.TypeFor[ipc.CreateOrganizationParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodOrganizationsRename, reflect.TypeFor[ipc.RenameOrganizationParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodOrganizationsUpdate, reflect.TypeFor[ipc.UpdateOrganizationParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodOrganizationsList, reflect.TypeFor[ipc.ListOrganizationsParams](), reflect.TypeFor[ipc.ListOrganizationsResult]()},
		{ipc.MethodGroupsCreate, reflect.TypeFor[ipc.CreateGroupParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodGroupsUpdate, reflect.TypeFor[ipc.UpdateGroupParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodGroupsMove, reflect.TypeFor[ipc.MoveGroupParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodGroupsArchive, reflect.TypeFor[ipc.ChangeGroupParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodGroupsUnarchive, reflect.TypeFor[ipc.ChangeGroupParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodGroupsList, reflect.TypeFor[ipc.ListGroupsParams](), reflect.TypeFor[ipc.ListGroupsResult]()},
		{ipc.MethodGroupsDelete, reflect.TypeFor[ipc.DeleteGroupParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContactsCreate, reflect.TypeFor[ipc.CreateContactParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContactsUpdate, reflect.TypeFor[ipc.UpdateContactParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContactsDelete, reflect.TypeFor[ipc.DeleteContactParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContactsList, reflect.TypeFor[ipc.ListContactsParams](), reflect.TypeFor[ipc.ListContactsResult]()},
		{ipc.MethodContactsGet, reflect.TypeFor[ipc.GetContactParams](), reflect.TypeFor[ipc.Contact]()},
		{ipc.MethodTasksAddLink, reflect.TypeFor[ipc.AddTaskLinkParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksUpdateLink, reflect.TypeFor[ipc.UpdateTaskLinkParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksRemoveLink, reflect.TypeFor[ipc.RemoveTaskRelationParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksAddContact, reflect.TypeFor[ipc.AddTaskContactParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksRemoveContact, reflect.TypeFor[ipc.RemoveTaskRelationParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContextPark, reflect.TypeFor[ipc.ParkContextParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContextResume, reflect.TypeFor[ipc.ResumeContextParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContextGet, reflect.TypeFor[ipc.GetContextParams](), reflect.TypeFor[ipc.GetContextResult]()},
		{ipc.MethodContextRecent, reflect.TypeFor[ipc.RecentContextsParams](), reflect.TypeFor[ipc.RecentContextsResult]()},
		{ipc.MethodContextChanges, reflect.TypeFor[ipc.ContextChangesParams](), reflect.TypeFor[ipc.ContextChangesResult]()},
		{ipc.MethodContextMarkSeen, reflect.TypeFor[ipc.MarkContextSeenParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContextFeedback, reflect.TypeFor[ipc.ContextFeedbackParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodAttentionGet, reflect.TypeFor[ipc.GetAttentionParams](), reflect.TypeFor[ipc.GetAttentionResult]()},
		{ipc.MethodAttentionSet, reflect.TypeFor[ipc.SetAttentionParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodContextItemsGet, reflect.TypeFor[ipc.GetContextItemParams](), reflect.TypeFor[ipc.ContextItemView]()},
		{ipc.MethodContextItemsList, reflect.TypeFor[ipc.ListContextItemsParams](), reflect.TypeFor[ipc.ListContextItemsResult]()},
		{ipc.MethodContextItemsRecord, reflect.TypeFor[ipc.RecordContextItemParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodReviewsList, reflect.TypeFor[ipc.ListReviewsParams](), reflect.TypeFor[ipc.ListReviewsResult]()},
		{ipc.MethodReviewsSet, reflect.TypeFor[ipc.SetReviewParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodReviewsResolve, reflect.TypeFor[ipc.ResolveReviewParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksSnooze, reflect.TypeFor[ipc.SnoozeTaskParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodTasksEndSnooze, reflect.TypeFor[ipc.EndSnoozeParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodRemindersAcknowledge, reflect.TypeFor[ipc.AcknowledgeReminderParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodRemindersCreate, reflect.TypeFor[ipc.CreateReminderParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodRemindersUpdate, reflect.TypeFor[ipc.UpdateReminderParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodRemindersDelete, reflect.TypeFor[ipc.DeleteReminderParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodAlertsList, reflect.TypeFor[ipc.ListAlertsParams](), reflect.TypeFor[ipc.ListAlertsResult]()},
		{ipc.MethodChannelsList, reflect.TypeFor[ipc.ListChannelsParams](), reflect.TypeFor[ipc.ListChannelsResult]()},
		{ipc.MethodChannelsGet, reflect.TypeFor[ipc.ChannelParams](), reflect.TypeFor[ipc.Channel]()},
		{ipc.MethodChannelsAdd, reflect.TypeFor[ipc.AddChannelParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodChannelsSetToken, reflect.TypeFor[ipc.SetChannelTokenParams](), reflect.TypeFor[ipc.SetChannelTokenResult]()},
		{ipc.MethodChannelsUpdate, reflect.TypeFor[ipc.UpdateChannelParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodChannelsPause, reflect.TypeFor[ipc.ChangeChannelParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodChannelsResume, reflect.TypeFor[ipc.ChangeChannelParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodChannelsPair, reflect.TypeFor[ipc.ChannelParams](), reflect.TypeFor[ipc.PairChannelResult]()},
		{ipc.MethodChannelsUnpair, reflect.TypeFor[ipc.ChangeChannelParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodChannelsTest, reflect.TypeFor[ipc.TestChannelParams](), reflect.TypeFor[ipc.TestChannelResult]()},
		{ipc.MethodChannelsRemove, reflect.TypeFor[ipc.ChangeChannelParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodSourcesList, reflect.TypeFor[ipc.ListSourcesParams](), reflect.TypeFor[ipc.ListSourcesResult]()},
		{ipc.MethodSourcesRuns, reflect.TypeFor[ipc.SourceRunsParams](), reflect.TypeFor[ipc.SourceRunsResult]()},
		{ipc.MethodSourcesSetSchedule, reflect.TypeFor[ipc.SetSourceScheduleParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodSourcesRefresh, reflect.TypeFor[ipc.RefreshSourceParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodSourcesAdd, reflect.TypeFor[ipc.AddSourceParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodSourcesSetToken, reflect.TypeFor[ipc.SetSourceTokenParams](), reflect.TypeFor[ipc.SourceConnection]()},
		{ipc.MethodSourcesMetrics, reflect.TypeFor[ipc.SourceMetricsParams](), reflect.TypeFor[ipc.SourceMetricsResult]()},
		{ipc.MethodSourcesMCP, reflect.TypeFor[ipc.MCPParams](), reflect.TypeFor[ipc.MCPResult]()},
		{ipc.MethodCollectItems, reflect.TypeFor[ipc.CollectItemsParams](), reflect.TypeFor[ipc.AssistResult]()},
		{ipc.MethodTasksAssist, reflect.TypeFor[ipc.AssistParams](), reflect.TypeFor[ipc.AssistResult]()},
		{ipc.MethodAssistanceGet, reflect.TypeFor[ipc.AssistanceParams](), reflect.TypeFor[application.AssistanceSettings]()},
		{ipc.MethodAssistanceSet, reflect.TypeFor[ipc.SetAssistanceParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodProposalsList, reflect.TypeFor[ipc.ListProposalsParams](), reflect.TypeFor[ipc.ListProposalsResult]()},
		{ipc.MethodProposalsAccept, reflect.TypeFor[ipc.AcceptProposalParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodProposalsAttach, reflect.TypeFor[ipc.AttachProposalParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodProposalsDismiss, reflect.TypeFor[ipc.DismissProposalParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodProposalsAssociate, reflect.TypeFor[ipc.AssociateProposalParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodProposalsSeparate, reflect.TypeFor[ipc.DismissProposalParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodAnalyzeNotes, reflect.TypeFor[ipc.AnalysisParams](), reflect.TypeFor[ipc.AnalysisResult]()},
		{ipc.MethodFlowsDefine, reflect.TypeFor[ipc.DefineFlowParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodFlowsShadow, reflect.TypeFor[ipc.ShadowFlowParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodFlowsActivate, reflect.TypeFor[ipc.FlowChangeParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodFlowsGet, reflect.TypeFor[ipc.GetFlowParams](), reflect.TypeFor[ipc.FlowSelection]()},
		{ipc.MethodFlowsRuns, reflect.TypeFor[ipc.FlowRunsParams](), reflect.TypeFor[ipc.FlowRunsResult]()},
		{ipc.MethodFlowsSuggest, reflect.TypeFor[ipc.AnalysisParams](), reflect.TypeFor[ipc.FlowSuggestion]()},
		{ipc.MethodCredentialsList, reflect.TypeFor[ipc.ListCredentialsParams](), reflect.TypeFor[ipc.ListCredentialsResult]()},
		{ipc.MethodCredentialsAdd, reflect.TypeFor[ipc.AddCredentialParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsReplaceSecret, reflect.TypeFor[ipc.ReplaceCredentialSecretParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsPause, reflect.TypeFor[ipc.PauseCredentialParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsResume, reflect.TypeFor[ipc.EnableCredentialParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsDisable, reflect.TypeFor[ipc.CredentialRevisionParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsEnable, reflect.TypeFor[ipc.EnableCredentialParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsRetry, reflect.TypeFor[ipc.CredentialRevisionParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsDelete, reflect.TypeFor[ipc.CredentialRevisionParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodCredentialsSetBudget, reflect.TypeFor[ipc.SetCredentialBudgetParams](), reflect.TypeFor[ipc.MutationResult]()},
		{ipc.MethodStoreBackup, reflect.TypeFor[ipc.StoreFileParams](), reflect.TypeFor[ipc.BackupResult]()},
		{ipc.MethodStoreExport, reflect.TypeFor[ipc.StoreFileParams](), reflect.TypeFor[ipc.ExportResult]()},
	}
}

// notification pairs a notification with the Go type of its params.
type notification struct {
	name   string
	params reflect.Type
}

func notifications() []notification {
	return []notification{
		{ipc.NotifyChangesCommitted, reflect.TypeFor[ipc.ChangesCommitted]()},
		{ipc.NotifyChangesResync, reflect.TypeFor[ipc.ChangesResync]()},
	}
}

// generator derives a JSON Schema (draft 2020-12) from the protocol types.
// It supports exactly what the protocol uses, and fails on anything else
// so that a new kind of field cannot silently get a wrong schema.
type generator struct {
	t      *testing.T
	defs   map[string]any
	strict map[reflect.Type]bool
}

type enumer interface{ Enum() []string }

func (g *generator) schema(t reflect.Type) map[string]any {
	switch {
	case t == reflect.TypeFor[jsontext.Value]():
		return map[string]any{}
	case t == reflect.TypeFor[time.Time]():
		return map[string]any{"type": "string", "format": "date-time"}
	case t.Implements(reflect.TypeFor[enumer]()):
		values, ok := reflect.TypeAssert[enumer](reflect.Zero(t))
		if !ok {
			g.t.Fatalf("%v does not list its values", t)
		}
		g.define(t, func() map[string]any { return map[string]any{"type": "string", "enum": values.Enum()} })
		return ref(t)
	}
	if patch, ok := patchOf(t); ok {
		// A member of an update: null clears its field, a value sets it.
		// The omitzero tag decides whether it is required: an absent
		// member of an update keeps its field, and the parent_id of
		// groups.move must be given as null or an ID.
		return map[string]any{"oneOf": []any{map[string]any{"type": "null"}, g.schema(patch)}}
	}
	// Separate ifs rather than a switch: an exhaustive switch over
	// reflect.Kind would have to list kinds the protocol never uses.
	k := t.Kind()
	if k == reflect.Pointer {
		return g.schema(t.Elem())
	}
	if k == reflect.String {
		return map[string]any{"type": "string"}
	}
	if k == reflect.Bool {
		return map[string]any{"type": "boolean"}
	}
	if k == reflect.Int || k == reflect.Int64 {
		return map[string]any{"type": "integer"}
	}
	if k == reflect.Slice {
		return map[string]any{"type": "array", "items": g.schema(t.Elem())}
	}
	if k == reflect.Struct {
		g.define(t, func() map[string]any { return g.object(t) })
		return ref(t)
	}
	g.t.Fatalf("the generator does not support %v", t)
	return nil
}

// patchOf returns the value type of an [ipc.Patch] type.
func patchOf(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != reflect.TypeFor[ipc.Patch[int]]().PkgPath() ||
		!strings.HasPrefix(t.Name(), "Patch[") {
		return nil, false
	}
	f, ok := t.FieldByName("value")
	return f.Type, ok
}

// Managed tools have their own Status, Scope and Event types. Reusing the
// existing task status, client scope or feed event would change the wire contract.
func schemaName(t reflect.Type) string {
	switch t.PkgPath() {
	case "github.com/stokaro/taskline/internal/connectors/mcpaccess", "github.com/stokaro/taskline/internal/mcptools":
		return "MCP" + t.Name()
	default:
		return t.Name()
	}
}

func ref(t reflect.Type) map[string]any { return map[string]any{"$ref": "#/$defs/" + schemaName(t)} }

func (g *generator) define(t reflect.Type, build func() map[string]any) {
	if _, ok := g.defs[schemaName(t)]; ok {
		return
	}
	g.defs[schemaName(t)] = nil // Reserve the name; a type may refer to itself.
	g.defs[schemaName(t)] = build()
}

func (g *generator) object(t reflect.Type) map[string]any {
	props := map[string]any{}
	var required []string
	g.fields(t, props, &required)
	out := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		out["required"] = required
	}
	if g.strict[t] {
		out["additionalProperties"] = false
	}
	return out
}

func (g *generator) fields(t reflect.Type, props map[string]any, required *[]string) {
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		tag, hasTag := f.Tag.Lookup("json")
		if f.Anonymous && !hasTag {
			g.fields(f.Type, props, required)
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			g.t.Fatalf("%v.%s needs a JSON name", t, f.Name)
		}
		s := g.schema(f.Type)
		if c, ok := f.Tag.Lookup("jsonschema"); ok {
			s = constrain(g.t, s, c)
		}
		props[name] = s
		if !slices.Contains(strings.Split(opts, ","), "omitzero") {
			*required = append(*required, name)
		}
	}
}

// constrain adds the constraints of a jsonschema tag, such as
// "minLength=1,maxLength=200", to a schema.
func constrain(t *testing.T, s map[string]any, tag string) map[string]any {
	t.Helper()
	out := maps.Clone(s)
	for item := range strings.SplitSeq(tag, ",") {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("malformed jsonschema tag %q", tag)
		}
		switch k {
		case "format", "const":
			out[k] = v
		case "minLength", "maxLength", "minimum", "maximum", "minItems", "maxItems":
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("jsonschema %s=%s: %v", k, v, err)
			}
			out[k] = n
		case "uniqueItems":
			b, err := strconv.ParseBool(v)
			if err != nil {
				t.Fatalf("jsonschema %s=%s: %v", k, v, err)
			}
			out[k] = b
		default:
			t.Fatalf("unknown jsonschema key %q", k)
		}
	}
	return out
}

func generate(t *testing.T) []byte {
	t.Helper()
	g := &generator{t: t, defs: map[string]any{}, strict: map[reflect.Type]bool{}}
	// The envelope and the params of hello and drain admit members that a
	// later version adds; the params of a versioned method do not.
	for _, m := range methods() {
		if !control(m.name) {
			g.strict[m.params] = true
		}
	}
	// The server decodes the members of versioned params strictly at any
	// depth.
	g.strict[reflect.TypeFor[ipc.DeadlineSpec]()] = true
	g.strict[reflect.TypeFor[ipc.ContactMethodSpec]()] = true
	g.strict[reflect.TypeFor[ipc.QuietHoursSpec]()] = true
	g.strict[reflect.TypeFor[ipc.AudienceSpec]()] = true
	g.strict[reflect.TypeFor[agents.Grant]()] = true
	envelope := map[string]any{}
	for _, part := range []struct {
		name string
		t    reflect.Type
	}{
		{"request", reflect.TypeFor[ipc.Request]()},
		{"response", reflect.TypeFor[ipc.Response]()},
		{"notification", reflect.TypeFor[ipc.Notification]()},
	} {
		envelope[part.name] = g.schema(part.t)["$ref"]
	}
	table := map[string]any{}
	for _, m := range methods() {
		table[m.name] = map[string]any{"params": g.schema(m.params)["$ref"], "result": g.schema(m.result)["$ref"]}
	}
	// The params of a notification are the core's to extend, as results
	// are.
	notes := map[string]any{}
	for _, n := range notifications() {
		notes[n.name] = map[string]any{"params": g.schema(n.params)["$ref"]}
	}
	// The output of `taskline version --json`, which a core reads from the
	// binary at its launch path before a handoff, is part of the contract.
	report := g.schema(reflect.TypeFor[ipc.VersionReport]())["$ref"]
	doc := map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id":     "urn:taskline:ipc:v1",
		"title":   "Taskline local protocol, version 1",
		"description": "Generated from internal/transport/local/ipc by TestSchemaIsCurrent; do not edit. " +
			"Each frame is one JSON-RPC 2.0 message followed by a newline.",
		"$defs": g.defs,
		"x-taskline": map[string]any{
			"api":             ipc.Supported(),
			"max_frame_bytes": ipc.MaxFrameSize,
			"envelope":        envelope,
			"methods":         table,
			"notifications":   notes,
			"version_report":  report,
		},
	}
	b, err := json.Marshal(doc, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// TestSchemaIsCurrent fails when the committed schema differs from the
// one the Go types produce. Run it with -update after changing the types.
func TestSchemaIsCurrent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	got := generate(t)
	if *update {
		c.Assert(os.WriteFile(schemaPath, got, 0o600), qt.IsNil)
		return
	}
	want, err := os.ReadFile(schemaPath)
	c.Assert(err, qt.IsNil, qt.Commentf("run go test ./internal/transport/local/ipc -run TestSchemaIsCurrent -update"))
	c.Assert(string(got), qt.Equals, string(want), qt.Commentf("the schema is stale; rerun the test with -update"))
}

func TestSchemaCoversEveryMethodAndResolves(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var names []string
	for _, m := range methods() {
		names = append(names, m.name)
	}
	c.Assert(names, qt.DeepEquals, ipc.Methods())
	names = nil
	for _, n := range notifications() {
		names = append(names, n.name)
	}
	c.Assert(names, qt.DeepEquals, ipc.Notifications())

	var doc struct {
		Defs map[string]jsontext.Value `json:"$defs"`
	}
	raw := generate(t)
	c.Assert(json.Unmarshal(raw, &doc), qt.IsNil)
	for _, part := range strings.Split(string(raw), `"#/$defs/`)[1:] {
		name, _, _ := strings.Cut(part, `"`)
		_, ok := doc.Defs[name]
		c.Assert(ok, qt.IsTrue, qt.Commentf("unresolved reference to %s", name))
	}
	closed := `"additionalProperties": false`
	c.Assert(string(doc.Defs["Request"]), qt.Not(qt.Contains), closed)
	for _, m := range methods() {
		check := qt.Contains
		if control(m.name) {
			check = qt.Not(qt.Contains)
		}
		c.Assert(string(doc.Defs[m.params.Name()]), check, closed, qt.Commentf("%s", m.name))
	}
	c.Assert(string(doc.Defs["VersionReport"]), qt.Not(qt.Contains), closed, qt.Commentf("a later build may add a member"))
	c.Assert(string(doc.Defs["Status"]), qt.Contains, `"`+string(domain.StatusCanceled)+`"`)
	c.Assert(string(doc.Defs["TaskSummary"]), qt.Contains, `"canceled_at"`)
	c.Assert(string(doc.Defs["MCPStatus"]), qt.Contains, `"notifications"`)
	c.Assert(string(doc.Defs["MCPScope"]), qt.Contains, `"credential"`)
	c.Assert(string(doc.Defs["MCPEvent"]), qt.Contains, `"classification"`)
	c.Assert(string(doc.Defs["Task"]), qt.Contains, `"details"`)
	c.Assert(string(doc.Defs["ReopenTaskParams"]), qt.Contains, `"expected_revision"`, qt.Commentf("embedded members are inlined"))
	c.Assert(string(doc.Defs["ListTasksParams"]), qt.Contains, `"uniqueItems": true`)
	c.Assert(string(doc.Defs["TaskSummary"]), qt.Not(qt.Contains), `"details"`)
	c.Assert(string(doc.Defs["TaskSummary"]), qt.Contains, `"pinned"`)
	var update struct {
		Properties map[string]map[string]jsontext.Value `json:"properties"`
		Required   []string                             `json:"required"`
	}
	c.Assert(json.Unmarshal(doc.Defs["UpdateTaskParams"], &update), qt.IsNil)
	c.Assert(update.Required, qt.DeepEquals, []string{"workspace_id", "idempotency_key", "id", "expected_revision"},
		qt.Commentf("no patch member is required"))
	c.Assert(string(update.Properties["excerpt"]["oneOf"]), qt.Contains, `"null"`, qt.Commentf("a patch member takes null or a value"))
	c.Assert(string(update.Properties["deadline"]["oneOf"]), qt.Contains, `"#/$defs/DeadlineSpec"`)
	c.Assert(string(doc.Defs["DeadlineSpec"]), qt.Contains, closed, qt.Commentf("the server decodes a deadline strictly"))
	c.Assert(string(doc.Defs["Deadline"]), qt.Not(qt.Contains), closed)
	var summary struct {
		Required []string `json:"required"`
	}
	c.Assert(json.Unmarshal(doc.Defs["TaskSummary"], &summary), qt.IsNil)
	c.Assert(summary.Required, qt.Contains, "deadline", qt.Commentf("reads always carry a deadline"))
	c.Assert(summary.Required, qt.Not(qt.Contains), "overdue_at")
	c.Assert(string(doc.Defs["FieldError"]), qt.Contains, `"candidates"`)
	var move struct {
		Required []string `json:"required"`
	}
	c.Assert(json.Unmarshal(doc.Defs["MoveGroupParams"], &move), qt.IsNil)
	c.Assert(move.Required, qt.Contains, "parent_id", qt.Commentf("a patch member without omitzero is required"))
	c.Assert(move.Required, qt.Not(qt.Contains), "after_id")
	c.Assert(string(doc.Defs["Group"]), qt.Contains, `"effective_organization_id"`)
	var complete struct {
		Required []string `json:"required"`
	}
	c.Assert(json.Unmarshal(doc.Defs["CompleteTaskParams"], &complete), qt.IsNil)
	c.Assert(complete.Required, qt.DeepEquals, []string{"workspace_id", "idempotency_key", "id"},
		qt.Commentf("a notification's Complete action sends no revision"))
	c.Assert(string(doc.Defs["Task"]), qt.Contains, `"#/$defs/Reminder"`)
	c.Assert(string(doc.Defs["TaskSummary"]), qt.Not(qt.Contains), `"reminders"`, qt.Commentf("list pages carry no reminders"))
	c.Assert(string(doc.Defs["MutationResult"]), qt.Contains, `"#/$defs/StaleState"`)
	c.Assert(string(doc.Defs["Outcome"]), qt.Contains, `"stale_action"`)
	// The quiet hours and the audience a client sets are decoded strictly;
	// those a read carries are the core's to extend.
	for _, name := range []string{"QuietHoursSpec", "AudienceSpec"} {
		c.Assert(string(doc.Defs[name]), qt.Contains, closed, qt.Commentf("%s", name))
	}
	for _, name := range []string{"QuietHours", "ChannelAudience", "Channel"} {
		c.Assert(string(doc.Defs[name]), qt.Not(qt.Contains), closed, qt.Commentf("%s", name))
	}
	// A channel carries no secret: neither the token, nor the pairing
	// code or its hash.
	for _, name := range []string{"Channel", "ChannelPairing", "SetChannelTokenResult", "TestChannelResult"} {
		for _, member := range []string{`"token"`, `"code"`, `"code_hash"`} {
			c.Assert(string(doc.Defs[name]), qt.Not(qt.Contains), member, qt.Commentf("%s", name))
		}
	}
	c.Assert(string(doc.Defs["PairChannelResult"]), qt.Contains, `"code"`)
	c.Assert(string(doc.Defs["MutationResult"]), qt.Contains, `"#/$defs/Channel"`)
	var add struct {
		Required []string `json:"required"`
	}
	c.Assert(json.Unmarshal(doc.Defs["AddChannelParams"], &add), qt.IsNil)
	c.Assert(add.Required, qt.DeepEquals, []string{"workspace_id", "idempotency_key", "name", "kind", "token"})
}
