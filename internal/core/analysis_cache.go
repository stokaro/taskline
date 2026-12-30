package core

import (
	"crypto/sha256"
	"encoding/json/v2"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func analysisFingerprint(q application.RouteTasks, notes []keyrouting.Note, call inference.Request) (application.AnalysisCacheKey, error) {
	payload, err := json.Marshal(struct {
		Version, Workspace, Principal, Model, Endpoint, System, Schema, Shape string
		MaxTokens                                                             int
		Notes                                                                 [sha256.Size]byte
	}{
		Version: "excerpt-policy-2", Workspace: q.Workspace.String(), Principal: q.Principal.String(),
		Model: q.Model, Endpoint: q.Endpoint, System: call.System, Schema: call.Schema.Name, Shape: string(call.Schema.JSON),
		MaxTokens: call.MaxOutputTokens, Notes: keyrouting.NoteDigest(notes),
	})
	if err != nil {
		return application.AnalysisCacheKey{}, err
	}
	return sha256.Sum256(payload), nil
}

func analysisResult(selection application.AnalysisSelection, notes []keyrouting.Note) (ipc.AnalysisResult, bool) {
	id, quote, ok := selection.Resolve(notes)
	if !ok || len(notes) == 0 {
		return ipc.AnalysisResult{}, false
	}
	if strings.HasPrefix(notes[0].ID, "proposal/") {
		// Context can help decide whether there is an action, but it
		// cannot substantiate a quote attributed to the source.
		parts := strings.Split(notes[0].ID, "/")
		if len(parts) != 5 || selection.NoteIndex > 1 {
			return ipc.AnalysisResult{}, false
		}
		revision, err := strconv.ParseInt(parts[4], 10, 64)
		if err != nil || revision < 1 {
			return ipc.AnalysisResult{}, false
		}
		out := ipc.AnalysisResult{State: ipc.AnalysisNoAction, ProposalID: parts[1], EvidenceID: parts[3], EvidenceRevision: revision}
		if selection.NoteIndex == 1 {
			out.State, out.Excerpt, out.Confidence = ipc.AnalysisExcerpt, quote, selection.Confidence
		}
		return out, true
	}
	if selection.NoteIndex == 0 {
		return ipc.AnalysisResult{State: ipc.AnalysisNoAction}, true
	}
	return ipc.AnalysisResult{State: ipc.AnalysisExcerpt, TaskID: id, Excerpt: quote, Confidence: selection.Confidence}, true
}
