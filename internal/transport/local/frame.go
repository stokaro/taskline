// Package local serves and calls the local protocol (package ipc) over a
// Unix socket: newline-delimited JSON-RPC 2.0 frames of at most
// ipc.MaxFrameSize bytes.
package local

import (
	"bufio"
	"bytes"
	"errors"
	"io"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Framing errors. Either one ends the session: after it, the position of
// the next frame in the stream is unknown or the peer is misbehaving.
var (
	ErrFrameTooLarge = errors.New("the frame exceeds the size limit")
	ErrTruncated     = errors.New("the stream ended inside a frame")
)

// initialBuffer is the first buffer a reader allocates. Most frames are
// small; the buffer grows up to the frame limit only when a frame needs it.
const initialBuffer = 4 << 10

// FrameReader splits a byte stream into frames.
type FrameReader struct {
	s *bufio.Scanner
}

// NewFrameReader returns a reader of the frames in r. A frame is the bytes
// before a newline; the frame and its newline together are at most limit
// bytes.
func NewFrameReader(r io.Reader, limit int) *FrameReader {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, min(initialBuffer, limit)), limit)
	// A newline ends a frame. Unlike bufio.ScanLines the split keeps a
	// carriage return as data, so the frame is what the peer sent, and it
	// reports trailing bytes without a newline as an error instead of a
	// final frame.
	s.Split(func(data []byte, atEOF bool) (advance int, token []byte, err error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return 0, nil, ErrTruncated
		}
		return 0, nil, nil
	})
	return &FrameReader{s: s}
}

// Next returns the next frame. The slice is valid until the next call. At
// the end of the stream it returns io.EOF.
func (r *FrameReader) Next() ([]byte, error) {
	if r.s.Scan() {
		return r.s.Bytes(), nil
	}
	err := r.s.Err()
	switch {
	case err == nil:
		return nil, io.EOF
	case errors.Is(err, bufio.ErrTooLong):
		return nil, ErrFrameTooLarge
	default:
		return nil, err
	}
}

// AppendFrame appends an encoded message and its newline to dst. It fails
// when the message contains a newline or the frame would exceed limit.
func AppendFrame(dst, encoded []byte, limit int) ([]byte, error) {
	if bytes.IndexByte(encoded, '\n') >= 0 {
		return dst, errors.New("an encoded message contains a newline")
	}
	if len(encoded)+1 > limit {
		return dst, errx.Wrap("encode a frame", ErrFrameTooLarge)
	}
	dst = append(dst, encoded...)
	return append(dst, '\n'), nil
}

// maxFrame is the frame limit of this protocol version.
const maxFrame = ipc.MaxFrameSize
