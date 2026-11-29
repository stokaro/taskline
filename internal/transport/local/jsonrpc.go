package local

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// RequestError says why a frame is not an acceptable request and how to
// answer it.
type RequestError struct {
	// ID is the request's id, or JSON null when the frame has none that
	// can be echoed.
	ID      jsontext.Value
	Code    int
	Message string
	// Fatal means the session ends after the error response: the frame
	// cannot be answered as a request, so the peer is not speaking the
	// protocol.
	Fatal bool
}

func (e *RequestError) Error() string { return e.Message }

// null is the JSON null value.
func null() jsontext.Value { return jsontext.Value("null") }

// ParseRequest decodes one frame. A frame that is not JSON, not an object
// or has no usable id gives a fatal error; any other defect gives an error
// that echoes the id, and the session continues. Members of the envelope
// that this version does not define are ignored, so a later client can add
// one without breaking hello with an older server.
func ParseRequest(frame []byte) (ipc.Request, error) {
	v := jsontext.Value(frame)
	if !v.IsValid() {
		return ipc.Request{}, &RequestError{ID: null(), Code: ipc.RPCParseError, Message: "the frame is not valid JSON", Fatal: true}
	}
	if kind(v) != '{' {
		return ipc.Request{}, &RequestError{
			ID: null(), Code: ipc.RPCInvalidRequest, Message: "the frame is not a JSON-RPC request object; batches are not supported",
			Fatal: true,
		}
	}
	var head struct {
		ID jsontext.Value `json:"id"`
	}
	if err := json.Unmarshal(frame, &head); err != nil || !usableID(head.ID) {
		return ipc.Request{}, &RequestError{
			ID: null(), Code: ipc.RPCInvalidRequest, Message: "the request has no id; it must be a string or a number", Fatal: true,
		}
	}
	id := bytes.Clone(head.ID)
	var req ipc.Request
	if err := json.Unmarshal(frame, &req); err != nil {
		return ipc.Request{}, &RequestError{ID: id, Code: ipc.RPCInvalidRequest, Message: "the request is malformed: " + err.Error()}
	}
	req.ID = id
	req.Params = bytes.Clone(req.Params)
	switch {
	case req.JSONRPC != ipc.JSONRPCVersion:
		return ipc.Request{}, &RequestError{ID: id, Code: ipc.RPCInvalidRequest, Message: `the jsonrpc member must be "2.0"`}
	case req.Method == "":
		return ipc.Request{}, &RequestError{ID: id, Code: ipc.RPCInvalidRequest, Message: "the request has no method"}
	case req.TimeoutMS < 0 || req.TimeoutMS > ipc.MaxTimeout.Milliseconds():
		return ipc.Request{}, &RequestError{
			ID: id, Code: ipc.RPCInvalidRequest,
			Message: "timeout_ms must be between 0 (the default deadline) and " + strconv.FormatInt(ipc.MaxTimeout.Milliseconds(), 10),
		}
	case len(req.Params) > 0 && kind(req.Params) != '{':
		return ipc.Request{}, &RequestError{ID: id, Code: ipc.RPCInvalidParams, Message: "params must be an object"}
	}
	return req, nil
}

// kind returns the first byte of a valid JSON value that is not
// whitespace: '{', '[', '"', 'n', 't', 'f', or a digit or '-' for a number.
func kind(v jsontext.Value) byte {
	trimmed := bytes.TrimLeft(v, " \t\r\n")
	if len(trimmed) == 0 {
		return 0
	}
	return trimmed[0]
}

func usableID(id jsontext.Value) bool {
	switch k := kind(id); {
	case k == '"':
		return true
	case k == '-' || (k >= '0' && k <= '9'):
		return true
	default:
		return false
	}
}

// decodeParams decodes the params of a versioned method into p. Absent
// params decode as an empty object, so a method without required members
// accepts either form. Unknown members are rejected: a client sends only
// members of the version that hello negotiated.
func decodeParams(params jsontext.Value, p any) error {
	if len(params) == 0 {
		params = jsontext.Value("{}")
	}
	return json.Unmarshal(params, p, json.RejectUnknownMembers(true))
}

// decodeHelloParams decodes the params of hello into p. Hello comes before
// a version is negotiated, so unknown members are ignored: a later client
// may add one.
func decodeHelloParams(params jsontext.Value, p any) error {
	if len(params) == 0 {
		params = jsontext.Value("{}")
	}
	return json.Unmarshal(params, p)
}
