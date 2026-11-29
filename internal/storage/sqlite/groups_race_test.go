package sqlite_test

import (
	"context"
	"database/sql"
	"strconv"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/testlimit"
)

// forestQuery returns the number of group rows that break the two levels
// or the depth encoding, and the deepest depth stored.
const forestQuery = `SELECT
	(SELECT count(*) FROM groups g LEFT JOIN groups p ON p.workspace_id = g.workspace_id AND p.id = g.parent_id
	 WHERE g.depth NOT IN (1, 2) OR (g.parent_id IS NULL) <> (g.depth = 1)
	    OR g.parent_id IS NOT NULL AND (p.id IS NULL OR p.parent_id IS NOT NULL OR g.parent_depth IS NOT p.depth)),
	(SELECT ifnull(max(depth), 0) FROM groups)`

func forestDepth(c *qt.C, db *sql.DB) (broken, deepest int) {
	c.Helper()
	c.Assert(db.QueryRowContext(bounded(c), forestQuery).Scan(&broken, &deepest), qt.IsNil)
	return broken, deepest
}

// TestRacingReparentsKeepTwoLevels moves each of a ring of root groups
// under the next one, all at once. Whatever order the moves commit in, a
// group that got a subgroup cannot become one and a subgroup cannot get
// one, so no two neighbors in the ring both move, at least one does, and
// no group ends up deeper than the second level.
func TestRacingReparentsKeepTwoLevels(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace

	const n = 8
	ring := make([]domain.GroupID, n)
	for i := range n {
		ring[i] = f.groupID()
		_, err := svc.CreateGroup(bounded(t), owner, application.CreateGroup{
			Workspace: ws, Key: f.key(), ID: ring[i], Name: "Group " + strconv.Itoa(i),
		})
		c.Assert(err, qt.IsNil)
	}
	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		cmd := application.MoveGroup{Workspace: ws, Key: f.key(), ID: ring[i], ExpectedRevision: 1, Parent: ring[(i+1)%n]}
		wg.Go(func() {
			<-start
			_, errs[i] = svc.MoveGroup(bounded(t), owner, cmd)
		})
	}
	close(start)
	wg.Wait()

	moved := 0
	for i, err := range errs {
		if err == nil {
			moved++
			c.Assert(errs[(i+1)%n], qt.IsNotNil, qt.Commentf("group %d moved under %d, which moved too", i, (i+1)%n))
			continue
		}
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("group %d", i))
		c.Assert(err, qt.ErrorMatches, `parent_id: .*`, qt.Commentf("group %d", i))
	}
	c.Assert(moved > 0, qt.IsTrue)
	broken, deepest := forestDepth(c, f.raw())
	c.Assert(broken, qt.Equals, 0)
	c.Assert(deepest, qt.Equals, 2)
}

// TestRacingRawReparentsKeepTwoLevels skips the core: two connections
// with foreign keys on, as the store has them, each make one root group
// a subgroup of the other at once. The schema alone lets one of them
// through.
func TestRacingRawReparentsKeepTwoLevels(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	a := f.newGroup(s, domain.Group{}, "A", "V")
	b := f.newGroup(s, domain.Group{}, "B", "k")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertGroup(ctx, a); err != nil {
			return err
		}
		return tx.InsertGroup(ctx, b)
	}), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)

	busy := strconv.FormatInt((2 * time.Second * testlimit.Scale).Milliseconds(), 10)
	conns := []*sql.Conn{foreignKeys(c, f), foreignKeys(c, f)}
	for _, conn := range conns {
		_, err := conn.ExecContext(bounded(c), `PRAGMA busy_timeout = `+busy)
		c.Assert(err, qt.IsNil)
	}
	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, pair := range [][2]domain.Group{{a, b}, {b, a}} {
		wg.Go(func() {
			<-start
			_, errs[i] = conns[i].ExecContext(bounded(c), `UPDATE groups SET parent_id = ?, depth = 2, parent_depth = 1 WHERE id = ?`,
				pair[1].ID().String(), pair[0].ID().String())
		})
	}
	close(start)
	wg.Wait()

	c.Assert((errs[0] == nil) != (errs[1] == nil), qt.IsTrue, qt.Commentf("%v", errs))
	for _, err := range errs {
		if err != nil {
			c.Assert(err, qt.ErrorMatches, `(?s).*FOREIGN KEY constraint failed.*`)
		}
	}
	broken, deepest := forestDepth(c, f.raw())
	c.Assert(broken, qt.Equals, 0)
	c.Assert(deepest, qt.Equals, 2)
}
