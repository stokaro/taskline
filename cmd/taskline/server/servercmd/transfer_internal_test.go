package servercmd

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core/transfer"
)

func TestTransferCommands(t *testing.T) {
	c := qt.New(t)
	owner := filepath.Join(t.TempDir(), "server")
	mac := filepath.Join(t.TempDir(), "local")
	var out bytes.Buffer
	action := func(args ...string) error {
		out.Reset()
		return run(t.Context(), append([]string{"transfer"}, args...), &out)
	}
	c.Assert(action(), qt.IsNotNil)
	c.Assert(action("identity"), qt.IsNotNil)
	c.Assert(action("identity", "-local", "relative"), qt.IsNotNil)
	c.Assert(action("identity", "-data", owner), qt.IsNotNil)
	c.Assert(action("identity", "-local", mac, "-data", owner), qt.IsNotNil)
	c.Assert(action("identity", "-local", mac), qt.IsNil)
	var local transfer.Endpoint
	c.Assert(json.Unmarshal(out.Bytes(), &local), qt.IsNil)
	c.Assert(local.Key, qt.Not(qt.Equals), "")
	c.Assert(local.Server, qt.Equals, "")
	out.Reset()
	c.Assert(run(t.Context(), []string{"init", "-data", owner}, &out), qt.IsNil)
	c.Assert(action("identity", "-data", owner), qt.IsNil)
	var server transfer.Endpoint
	c.Assert(json.Unmarshal(out.Bytes(), &server), qt.IsNil)
	c.Assert(server.Server, qt.Not(qt.Equals), "")
	c.Assert(server.Key, qt.Not(qt.Equals), local.Key)
	c.Assert(action("offer", "-data", owner, "-peer", server.Key), qt.IsNotNil)
	c.Assert(action("offer", "-data", owner, "-peer", local.Key), qt.IsNil)
	receipt := filepath.Join(t.TempDir(), "offer.json")
	c.Assert(os.WriteFile(receipt, out.Bytes(), 0o600), qt.IsNil)
	c.Assert(action("freeze", "-local", mac, "-peer", server.Key, "-in", receipt), qt.ErrorMatches, ".*live store.*")
	c.Assert(action("freeze", "-local", mac, "-peer", server.Key, "-in", receipt+".absent"), qt.IsNotNil)
	c.Assert(action("status", "-data", owner), qt.IsNil)
	var offer transfer.Receipt
	c.Assert(json.Unmarshal(out.Bytes(), &offer), qt.IsNil)
	c.Assert(offer.Plan.Target, qt.DeepEquals, server)
	c.Assert(offer.Plan.Source.Key, qt.Equals, local.Key)
	c.Assert(action("cancel", "-data", owner), qt.IsNil)
	c.Assert(action("unknown", "-data", owner), qt.IsNotNil)
}
