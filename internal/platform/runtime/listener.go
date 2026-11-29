package runtime

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/go-extras/errx"
)

// Listener is a Unix socket listener that [Listen] published at a path.
// Closing it removes the socket file at that path, as closing a
// [net.UnixListener] removes the file that it bound, unless
// [Listener.SetUnlinkOnClose] turned that off.
type Listener struct {
	*net.UnixListener
	path   string
	unlink bool
	once   sync.Once
}

// Listen creates the Unix socket at path, restricted to its owner, and
// verifies the result. Closing the listener removes the socket file.
//
// A socket gets the mode that the process umask leaves when bind(2)
// creates it, and only a chmod after that restricts it. So Listen binds
// the socket under [BindName] in the directory of path, restricts it there
// and then links it at path: a client never finds a socket at path with
// another mode. Like bind(2), the link fails when path exists, so Listen
// never replaces an entry. The bind name is the same for every socket, so
// only one Listen at a time may run in a directory; a core listens while it
// holds the single-instance lock.
func Listen(ctx context.Context, path string) (*Listener, error) {
	return bindAndPublish(ctx, path, func(string) {})
}

// bindAndPublish is [Listen]. It calls beforePublish with the bind path
// once the socket is bound there and restricted, right before it checks the
// socket's mode and links it at path.
func bindAndPublish(ctx context.Context, path string, beforePublish func(bound string)) (*Listener, error) {
	bound := filepath.Join(filepath.Dir(path), BindName)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", bound)
	if err != nil {
		return nil, errx.Wrap("listen on "+path, err)
	}
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		return nil, errors.Join(errors.New("listen on "+path+": not a Unix listener"), ln.Close())
	}
	// Until the socket is published, closing ul removes the bind path.
	if err = os.Chmod(bound, socketMode); err != nil {
		return nil, errors.Join(errx.Wrap("restrict the socket", err), ul.Close())
	}
	beforePublish(bound)
	// The check comes before the link, so a socket whose mode the chmod
	// did not set, as on a file system that ignores it, is never
	// published.
	if err = checkSocketMode(bound); err != nil {
		return nil, errors.Join(err, ul.Close())
	}
	if err = os.Link(bound, path); err != nil {
		return nil, errors.Join(errx.Wrap("publish the socket at "+path, err), ul.Close())
	}
	ul.SetUnlinkOnClose(false)
	l := &Listener{UnixListener: ul, path: path, unlink: true}
	if err = os.Remove(bound); err != nil {
		return nil, errors.Join(errx.Wrap("remove the bind path of the socket", err), l.Close())
	}
	return l, nil
}

// Addr returns the address of the path that the socket was published at,
// not of its bind path. The connections it accepts still report the bind
// path, [BindName], as their local address.
func (l *Listener) Addr() net.Addr { return &net.UnixAddr{Name: l.path, Net: "unix"} }

// SetUnlinkOnClose sets whether Close removes the socket file, as
// [net.UnixListener.SetUnlinkOnClose] does.
func (l *Listener) SetUnlinkOnClose(unlink bool) { l.unlink = unlink }

// Close removes the socket file, unless [Listener.SetUnlinkOnClose] turned
// that off, and closes the listener. A socket file that is gone already is
// not an error. Like a [net.UnixListener], it removes the file only on the
// first call.
func (l *Listener) Close() error {
	var err error
	l.once.Do(func() {
		if l.unlink {
			err = os.Remove(l.path)
		}
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return errors.Join(errx.Wrap("remove the socket", err), l.UnixListener.Close())
}

// clearUnpublishedSocket removes a socket that a core left at the bind
// path in dir without publishing it, which a core killed in that moment
// does. The rule is the one for the socket path ([Claim]): anything that
// is not the user's own socket is refused, and so is a socket that
// accepts a connection, although the lock is free. Only a socket that
// nothing listens on is removed.
func clearUnpublishedSocket(ctx context.Context, dir string) error {
	bound := filepath.Join(dir, BindName)
	if _, err := os.Lstat(bound); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := checkSocket(bound); err != nil {
		return err
	}
	var d net.Dialer
	if conn, err := d.DialContext(ctx, "unix", bound); err == nil {
		return errors.Join(errx.Classify(errors.New("the lock is free but a server listens on "+bound), ErrEndpointInUse), conn.Close())
	}
	return errx.Wrap("remove the unpublished socket", os.Remove(bound))
}
