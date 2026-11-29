package contract_test

import (
	"testing"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// The source every test reads.
const (
	connectionID = "5c000000-0000-4000-8000-000000000001"
	prefix       = "https://tracker.example/acme/site/"
)

// start is the time the tests count from.
func start() time.Time { return time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC) }

func minutes(n int) time.Time { return start().Add(time.Duration(n) * time.Minute) }

func source(tb testing.TB) contract.Source {
	tb.Helper()
	id, err := domain.ParseSourceConnectionID(connectionID)
	if err != nil {
		tb.Fatal(err)
	}
	return contract.Source{Connection: id, Provider: "tracker", Account: "ada@example.org", Resource: "acme/site"}
}

func request(tb testing.TB) contract.Request {
	tb.Helper()
	return contract.Request{Source: source(tb), Until: minutes(10), Limit: 10}
}

// item returns a valid item of the test source.
func item(id string) contract.Item {
	return contract.Item{
		ExternalID: id, Version: "r1", Kind: "issue", URL: prefix + "issues/" + id, Title: "Fix the build", Body: "It fails on main.",
		Status: contract.StatusOpen, CreatedAt: minutes(1), UpdatedAt: minutes(2),
	}
}

// observed checks one item and returns its observation; the item must be
// valid.
func observed(tb testing.TB, it contract.Item) contract.Observation {
	tb.Helper()
	got, err := contract.Check([]string{prefix}, request(tb), contract.Page{Items: []contract.Item{it}})
	if err != nil {
		tb.Fatal(err)
	}
	if len(got.Observations) != 1 {
		tb.Fatalf("the item is not valid: %+v", got.Holes)
	}
	return got.Observations[0]
}
