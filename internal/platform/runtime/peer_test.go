package runtime_test

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/runtime"
)

// unixPair returns both ends of a Unix socket connection.
func unixPair(c *qt.C) (client, server net.Conn) {
	c.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(c.Context(), "unix", filepath.Join(shortDir(c), "s"))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	var d net.Dialer
	client, err = d.DialContext(c.Context(), "unix", ln.Addr().String())
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(client.Close(), qt.IsNil) })
	server, err = ln.Accept()
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(server.Close(), qt.IsNil) })
	return client, server
}

func TestCheckPeerReadsTheUserOfBothEnds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	client, server := unixPair(c)
	uid := os.Geteuid()

	for name, conn := range map[string]net.Conn{"client": client, "server": server} {
		c.Assert(runtime.CheckPeer(conn, uid), qt.IsNil, qt.Commentf("%s end", name))
		err := runtime.CheckPeer(conn, uid+1)
		c.Assert(err, qt.ErrorIs, runtime.ErrInsecure, qt.Commentf("%s end", name))
		c.Assert(err, qt.ErrorMatches, "the peer runs as user "+strconv.Itoa(uid)+", not "+strconv.Itoa(uid+1))
	}
}

func TestCheckPeerRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	pipe, other := net.Pipe()
	c.Cleanup(func() { c.Check(errors.Join(pipe.Close(), other.Close()), qt.IsNil) })
	err := runtime.CheckPeer(pipe, os.Geteuid())
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
	c.Assert(err, qt.ErrorMatches, "the connection is not a Unix socket connection")

	var lc net.ListenConfig
	closed, err := lc.ListenPacket(c.Context(), "unixgram", filepath.Join(shortDir(c), "g"))
	c.Assert(err, qt.IsNil)
	c.Assert(closed.Close(), qt.IsNil)
	conn, ok := closed.(*net.UnixConn)
	c.Assert(ok, qt.IsTrue)
	c.Assert(runtime.CheckPeer(conn, os.Geteuid()), qt.ErrorMatches, "inspect the peer: .*")

	// An unconnected socket has no peer: darwin reports an error, Linux
	// a user that is not this one.
	unconnected, err := lc.ListenPacket(c.Context(), "unixgram", filepath.Join(shortDir(c), "g"))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(unconnected.Close(), qt.IsNil) })
	conn, ok = unconnected.(*net.UnixConn)
	c.Assert(ok, qt.IsTrue)
	c.Assert(runtime.CheckPeer(conn, os.Geteuid()), qt.IsNotNil)
}
