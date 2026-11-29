package runtime

import (
	"errors"
	"net"
	"strconv"

	"github.com/go-extras/errx"
)

// CheckPeer refuses a connection unless it is a Unix socket connection
// whose peer ran as the user uid when the connection was made. The kernel
// records that user on both ends (LOCAL_PEERCRED on darwin, SO_PEERCRED on
// Linux), so neither the server nor a client relies on the socket's file
// permissions alone.
func CheckPeer(conn net.Conn, uid int) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errx.Classify(errors.New("the connection is not a Unix socket connection"), ErrInsecure)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return errx.Wrap("inspect the peer", err)
	}
	var peer int
	var credErr error
	if err := raw.Control(func(fd uintptr) { peer, credErr = peerUID(int(fd)) }); err != nil {
		return errx.Wrap("inspect the peer", err)
	}
	if credErr != nil {
		return errx.Wrap("read the peer credentials", credErr)
	}
	if peer != uid {
		return errx.Classify(errors.New("the peer runs as user "+strconv.Itoa(peer)+", not "+strconv.Itoa(uid)), ErrInsecure)
	}
	return nil
}
