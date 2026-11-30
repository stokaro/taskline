package core

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"sync"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const maxAnalysisCache = 128

type analysisKey [sha256.Size]byte

type analysisCacheEntry struct {
	result  ipc.AnalysisResult
	binding application.AnalysisBinding
}

// analysisCache keeps only validated excerpts and no-action results.
// The bounded cache belongs to one helper instance, so restoring or
// reopening the store never makes an old analysis look fresh.
type analysisCache struct {
	mu    sync.Mutex
	items map[analysisKey]analysisCacheEntry
	order []analysisKey
}

func (c *analysisCache) get(key analysisKey) (analysisCacheEntry, bool) {
	if c == nil {
		return analysisCacheEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.items[key]
	return entry, ok
}

func (c *analysisCache) remember(key analysisKey, entry analysisCacheEntry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[analysisKey]analysisCacheEntry{}
	}
	if _, ok := c.items[key]; !ok {
		if len(c.order) == maxAnalysisCache {
			delete(c.items, c.order[0])
			c.order = c.order[1:]
		}
		c.order = append(c.order, key)
	}
	c.items[key] = entry
}

func analysisFingerprint(q application.RouteTasks, notes []keyrouting.Note, call inference.Request) (analysisKey, error) {
	payload, err := json.Marshal(struct {
		Version, Workspace, Principal, Model, Endpoint, System, Schema, Shape string
		MaxTokens                                                             int
		Notes                                                                 [sha256.Size]byte
	}{
		Version: "excerpt-policy-1", Workspace: q.Workspace.String(), Principal: q.Principal.String(),
		Model: q.Model, Endpoint: q.Endpoint, System: call.System, Schema: call.Schema.Name, Shape: string(call.Schema.JSON),
		MaxTokens: call.MaxOutputTokens, Notes: keyrouting.NoteDigest(notes),
	})
	if err != nil {
		return analysisKey{}, err
	}
	return sha256.Sum256(payload), nil
}

func (a noteAnalyzer) reuse(
	ctx context.Context, ws domain.WorkspaceID, route application.TaskRoute, key analysisKey,
) (ipc.AnalysisResult, bool) {
	entry, ok := a.cache.get(key)
	if !ok {
		return ipc.AnalysisResult{}, false
	}
	grants := route.Decision.Grants()
	for i := range grants {
		if grants[i].CredentialID() != entry.binding.Credential {
			continue
		}
		if err := a.svc.VerifyAnalysisResult(ctx, ws, route.Notes, entry.binding); err == nil {
			return entry.result, true
		}
		break
	}
	return ipc.AnalysisResult{}, false
}
