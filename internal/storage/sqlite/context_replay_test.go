package sqlite_test

import (
	"encoding/json/v2"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

var contextDirectory = flag.String("context-record-dir", "", "write new context baseline recordings into this directory")

type replayScenario struct {
	ID        string   `json:"id"`
	Partition string   `json:"partition"`
	Initial   []string `json:"initial_obligations"`
	Events    []struct {
		ID       string    `json:"id"`
		Record   string    `json:"record"`
		Text     string    `json:"text"`
		Source   string    `json:"source"`
		Coverage string    `json:"coverage"`
		Received time.Time `json:"received_at"`
	} `json:"events"`
}

type replayChange struct {
	Event     string    `json:"event"`
	Reference string    `json:"reference,omitzero"`
	VisibleAt time.Time `json:"visible_at,omitzero"`
}

type replayRow struct {
	ID          string         `json:"id"`
	Open        []string       `json:"open_references"`
	Important   []replayChange `json:"important_changes"`
	Suggestions []replayChange `json:"suggestions"`
	Alerts      []string       `json:"alerts"`
	Steps       int64          `json:"review_steps"`
}

// TestRecordContextBaseline exercises the real collector, SQLite review
// queue and context feed. Only the scorer reads the reference labels.
// The simulated reviewer saves each new record as a fact in the group,
// accepts every proposal, and acknowledges each exposed group change.
// This deliberately measures the cost of the unfiltered workflow.
func TestRecordContextBaseline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	data, err := os.ReadFile("../../evaluation/testdata/context-v1-inputs.json")
	c.Assert(err, qt.IsNil)
	var inputs struct {
		Version   string           `json:"version"`
		Scenarios []replayScenario `json:"scenarios"`
	}
	c.Assert(json.Unmarshal(data, &inputs), qt.IsNil)
	for _, partition := range []string{"development", "held-out"} {
		var rows []replayRow
		gaps, requests := 0, 0
		for i := range inputs.Scenarios {
			s := &inputs.Scenarios[i]
			if s.Partition != partition {
				continue
			}
			row, holes, calls := s.record(c)
			gaps += holes
			requests += calls
			rows = append(rows, row)
		}
		c.Assert(rows, qt.HasLen, 5)
		c.Assert(gaps, qt.Equals, 2)
		t.Logf("%s: %d unavailable or partial events, %d fixture page requests", partition, gaps, requests)
		if *contextDirectory != "" {
			writeContextRows(c, inputs.Version, partition, rows)
		}
	}
}

func (s *replayScenario) record(c *qt.C) (row replayRow, gaps, requests int) {
	c.Helper()
	row = replayRow{ID: s.ID}
	e := newCollectionEnv(c, fake.Config{})
	c.Assert(e.source.Manifest().ModelBacked, qt.IsFalse)
	refs := map[domain.TaskID]string{}
	for _, id := range s.Initial {
		task := reviewTask(c, e.provenanceEnv, id)
		refs[task.ID()] = "initial/" + id
	}
	seen := map[string]bool{}
	target := domain.GroupContext(e.work)
	for _, ev := range s.Events {
		if ev.Coverage != "complete" {
			gaps++
			continue
		}
		key := ev.Source + ":" + ev.Record
		if seen[key] {
			e.resync(c)
			c.Assert(e.proposals(c), qt.HasLen, 0)
			c.Assert(changesOfContext(c, e.provenanceEnv, target).Changes, qt.HasLen, 0)
			continue
		}
		seen[key] = true
		external := key[:strings.LastIndexByte(key, ':')]
		// Measure elapsed work, never use wall time to drive the fake
		// provider, scheduled runs, review choices or scoring labels.
		start := clock.Real{}.Now()
		e.put(external, ev.Text, e.at+1)
		e.scan(c)
		pending := e.proposals(c)
		for i := range pending {
			p := pending[i].Proposal
			row.Suggestions = append(row.Suggestions, replayChange{Event: ev.ID, Reference: ev.ID})
			recordSourceContextItem(c, e, external, ev.Text, target)
			accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
				Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(), Group: e.work,
			})
			c.Assert(err, qt.IsNil)
			refs[accepted.Task().ID()] = ev.ID
		}
		page := changesOfContext(c, e.provenanceEnv, target)
		if len(page.Changes) != 0 {
			elapsed := clock.Real{}.Now().Sub(start)
			c.Assert(ev.Received.IsZero(), qt.IsFalse)
			row.Important = append(row.Important, replayChange{Event: ev.ID, VisibleAt: ev.Received.Add(elapsed)})
			markOnlyContextChange(c, e.provenanceEnv, target, page)
		}
	}
	for id, ref := range refs {
		if readTaskWithReview(c, e.provenanceEnv, id).Task.Status().Active() {
			row.Open = append(row.Open, ref)
		}
	}
	metrics, err := e.svc.SourceMetrics(bounded(c), e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics.AcquisitionAttempts+metrics.AnalysisAttempts+metrics.ReminderOccurrences, qt.Equals, int64(0))
	c.Assert(metrics.ChangesSeen, qt.Equals, int64(len(row.Important)))
	c.Assert(metrics.Accepted, qt.Equals, int64(len(row.Suggestions)))
	row.Steps = metrics.ReviewCommands
	slices.Sort(row.Open)
	return row, gaps, e.source.Requests()
}

func writeContextRows(c *qt.C, version, partition string, rows []replayRow) {
	c.Helper()
	// No model adapter or interpretation pipeline is installed in this fixture.
	usage := map[string]int{"calls": 0, "input_tokens": 0, "output_tokens": 0, "cost_micros": 0}
	data, err := json.Marshal(map[string]any{
		"corpus": version, "partition": partition, "recorder": "sqlite-unfiltered-v2",
		"acquisition": usage, "interpretation": usage, "scenarios": rows,
	}, json.Deterministic(true))
	c.Assert(err, qt.IsNil)
	path := filepath.Join(*contextDirectory, partition+".json")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- exclusive test output
	c.Assert(err, qt.IsNil)
	_, err = file.Write(data)
	c.Assert(file.Close(), qt.IsNil)
	c.Assert(err, qt.IsNil)
}
