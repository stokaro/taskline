package application_test

import (
	"errors"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

// Collection through the command layer, whatever the source, the runs
// and the person do in between: edits and deletions at the source, runs
// that lose a page, expired cursors, full resynchronizations and
// decisions. Every object has at most one proposal; a decision is never
// undone by a later scan; only an acceptance makes a task, one per
// accepted proposal; and once a full scan ends, the evidence of every
// object is its latest state at the source.
func TestCollectionThroughTheCommandLayer(t *testing.T) {
	t.Parallel()
	ops := []string{"put", "delete", "scan", "resync", "lose", "expire", "accept", "dismiss"}
	rapid.Check(t, func(rt *rapid.T) {
		c := qt.New(t)
		e := newEnv(c)
		m := &collectionModel{
			k:    e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{}),
			live: map[string]string{}, decided: map[string]domain.ProposalState{},
		}
		for range rapid.IntRange(1, 25).Draw(rt, "steps") {
			m.step(rt, rapid.SampledFrom(ops).Draw(rt, "op"), rapid.SampledFrom(modelObjects).Draw(rt, "object"))
			checkCollection(rt, m.k, modelObjects, m.decided)
		}
		m.step(rt, "resync", "")
		checkCollection(rt, m.k, modelObjects, m.decided)
		m.checkEvidence(rt)
	})
}

// modelObjects are the source objects of the property.
var modelObjects = []string{"a", "b", "c", "d"}

// collectionModel is what the source holds and what the person decided.
type collectionModel struct {
	k       *collection
	live    map[string]string
	decided map[string]domain.ProposalState
	edits   int
}

func (m *collectionModel) step(rt *rapid.T, op, id string) {
	k := m.k
	switch op {
	case "put":
		m.edits++
		title := "Task " + id + " #" + strconv.Itoa(m.edits)
		k.put(id, title, k.at+1)
		m.live[id] = title
	case "delete":
		if _, ok := m.live[id]; ok {
			// The source's clock never runs back: a deletion takes the
			// minute of the edits since the last scan, so an object made
			// again after it is not older than its tombstone, which the
			// contract would rightly take as stale.
			k.source.Delete(sourceAccount, sourceResource, id, minute(k.at+1))
			delete(m.live, id)
		}
	case "scan", "resync":
		if got := k.scan(run{resync: op == "resync"}); got.err != nil {
			rt.Fatalf("%s: %v", op, got.err)
		}
	case "lose":
		if got := k.scan(run{lose: 1}); got.err != nil && !errors.Is(got.err, errLost) {
			rt.Fatalf("lose: %v", got.err)
		}
	case "expire":
		k.source.ExpireCursors()
	case "accept", "dismiss":
		m.decide(rt, op, id)
	}
}

// decide accepts or dismisses the object's proposal when it is pending.
func (m *collectionModel) decide(rt *rapid.T, op, id string) {
	p, ok := m.k.proposal(id)
	if !ok || p.State() != domain.ProposalPending {
		return
	}
	decide, want := m.k.e.dismiss, domain.ProposalDismissed
	if op == "accept" {
		decide, want = m.k.e.accept, domain.ProposalAccepted
	}
	if _, err := decide(p); err != nil {
		rt.Fatalf("%s %s: %v", op, id, err)
	}
	m.decided[id] = want
}

// checkEvidence checks, after a full scan, that the evidence of every
// object is its latest state at the source.
func (m *collectionModel) checkEvidence(rt *rapid.T) {
	for _, id := range modelObjects {
		title, isLive := m.live[id]
		ev, held := m.k.heldEvidence(id)
		switch {
		case isLive && (!held || ev.State != application.EvidencePresent || ev.Title != title):
			rt.Fatalf("object %s is %q at the source, the evidence %+v (held %v)", id, title, ev, held)
		case !isLive && held && ev.State == application.EvidencePresent:
			rt.Fatalf("object %s is gone at the source, its evidence is still present", id)
		}
	}
}

// checkCollection checks what holds after every step: at most one
// proposal per object, decisions kept, and one task per acceptance.
func checkCollection(rt *rapid.T, k *collection, objects []string, decided map[string]domain.ProposalState) {
	snap := k.e.store.snapshot()
	if n := len(snap.collection.proposals); n > len(objects) {
		rt.Fatalf("%d proposals of %d objects", n, len(objects))
	}
	accepted := 0
	for _, id := range objects {
		want, ok := decided[id]
		if !ok {
			continue
		}
		p, found := k.proposal(id)
		if !found || p.State() != want {
			rt.Fatalf("the proposal of %s was %s, it is %v (found %v)", id, want, p.State(), found)
		}
		if want == domain.ProposalAccepted {
			accepted++
		}
	}
	if len(snap.tasks) != accepted {
		rt.Fatalf("%d tasks for %d accepted proposals", len(snap.tasks), accepted)
	}
}
