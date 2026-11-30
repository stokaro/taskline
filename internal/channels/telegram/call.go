package telegram

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// origin is the one origin the adapter talks to. Nothing but this
// constant and the token of a call makes a URL.
const origin = "https://api.telegram.org"

// Bounds of the wait a rate limit asks for.
const (
	// The wait after a 429 that names none.
	defaultRetryAfter = 30 * time.Second
	// The longest wait the adapter passes on.
	maxRetryAfter = time.Hour
)

// Bounds of a bot token: the ID of the bot, a colon and its secret.
const (
	maxTokenID     = 20
	minTokenSecret = 30
	maxTokenSecret = 64
)

// request is one call of the Bot API.
type request struct {
	// method is the method of the Bot API, the last segment of the path.
	method string
	// params is the parameters of the method, which go as a JSON object.
	params any
	// timeout bounds the whole exchange, within the caller's context.
	timeout time.Duration
	// maxBody is the most bytes of the answer the call reads.
	maxBody int64
}

// failure is why a call failed, before the operation it was made for
// turns it into a fault.
type failure struct {
	code       domain.ChannelFault
	status     int
	retryAfter time.Duration
	// ambiguous reports that the Bot API may have done what was asked.
	ambiguous bool
	// tooLarge reports an answer with a success status that is longer
	// than the call reads.
	tooLarge bool
}

// fault returns the failure as the fault of an operation. It leaves
// Ambiguous clear: only Send reports it.
func (f *failure) fault(op string) *channels.FaultError {
	return &channels.FaultError{Code: f.code, Op: op, Status: f.status, RetryAfter: f.retryAfter}
}

// refused is the failure of arguments the adapter does not send.
func refused() *failure { return &failure{code: domain.FaultRejected} }

// undocumented is the failure of an answer that reports success with a
// result that is not the documented JSON. What was asked may be done.
func undocumented() *failure {
	return &failure{code: domain.FaultUnavailable, status: http.StatusOK, ambiguous: true}
}

// answer is the JSON object every answer of the Bot API is.
type answer struct {
	OK          bool           `json:"ok"`
	Result      jsontext.Value `json:"result"`
	ErrorCode   int            `json:"error_code"`
	Description string         `json:"description"`
	Parameters  struct {
		RetryAfter int64 `json:"retry_after"`
	} `json:"parameters"`
}

// call makes one call of the Bot API with the token of the credentials
// and returns the result of its answer. Nothing of an error of the
// transport or of the body of the answer reaches the failure: both can
// name the URL, which holds the token.
func (a *Adapter) call(ctx context.Context, auth channels.Credentials, r request) (jsontext.Value, *failure) {
	if !validToken(auth.Token) {
		return nil, &failure{code: domain.FaultUnauthorized}
	}
	// The encoder refuses text that is not valid UTF-8, which is the one
	// thing in the parameters of a call that JSON cannot carry.
	body, err := json.Marshal(r.params)
	if err != nil {
		return nil, refused()
	}
	if ctx.Err() != nil {
		return nil, &failure{code: domain.FaultUnavailable}
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	// A request is written to a connection, so one that never got a
	// connection did not leave. Only the adapter's own transport is known
	// to report its connections; with any other, a failed request may
	// have left.
	var connected atomic.Bool
	if a.traced {
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		})
	}
	// The origin is the only text that is parsed into the URL. The token
	// was checked to hold nothing a path treats specially, and is set as
	// the path itself.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin, bytes.NewReader(body))
	if err != nil {
		// Not reached: the method and the origin are constants.
		return nil, &failure{code: domain.FaultUnavailable}
	}
	req.URL.Path = "/bot" + string(auth.Token) + "/" + r.method
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	// One round trip and no http.Client: nothing follows a redirect.
	resp, err := a.transport.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return nil, &failure{code: domain.FaultUnavailable, ambiguous: !a.traced || connected.Load()}
	}
	// One byte more than the limit tells a longer answer from one that
	// fits. A body that does not close counts as one that was not read.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, r.maxBody+1))
	err = errors.Join(err, resp.Body.Close())
	return settle(resp.StatusCode, raw, r.maxBody, err)
}

// validToken reports whether the token has the shape of a bot token: 1 to
// 20 digits, a colon, and 30 to 64 letters, digits, '_' or '-'. Such a
// token is one segment of a path and nothing else.
func validToken(token []byte) bool {
	id, secret, found := bytes.Cut(token, []byte{':'})
	if !found || len(id) < 1 || len(id) > maxTokenID || len(secret) < minTokenSecret || len(secret) > maxTokenSecret {
		return false
	}
	for _, b := range id {
		if b < '0' || b > '9' {
			return false
		}
	}
	for _, b := range secret {
		if !wordByte(b) && b != '-' {
			return false
		}
	}
	return true
}

// wordByte reports whether b is an ASCII letter, a digit or '_'.
func wordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

// settle judges an answer by its status and, when it was read within the
// limit and is the documented JSON, by its body. The error_code of the
// body wins over the status when it is the code of an error. A redirect
// is judged by its status alone: its body is not the Bot API's.
func settle(status int, raw []byte, limit int64, readErr error) (jsontext.Value, *failure) {
	success := status >= 200 && status <= 299
	var ans answer
	switch {
	case readErr != nil, status >= 300 && status <= 399:
		return nil, classify(status, nil)
	case int64(len(raw)) > limit:
		f := classify(status, nil)
		f.tooLarge = success
		return nil, f
	case unmarshal(raw, &ans) != nil:
		return nil, classify(status, nil)
	case success && ans.OK:
		return ans.Result, nil
	}
	code := status
	if !ans.OK && ans.ErrorCode >= 400 && ans.ErrorCode <= 599 {
		code = ans.ErrorCode
	}
	return nil, classify(code, &ans)
}

// classify returns the failure of an answer with the status code. The
// answer is nil when its body is not the documented JSON. Every 4xx is a
// refusal of the request; anything else leaves open whether the Bot API
// did what was asked.
func classify(code int, ans *answer) *failure {
	f := &failure{code: domain.FaultUnavailable, status: code}
	switch {
	case code == http.StatusUnauthorized, code == http.StatusNotFound:
		f.code = domain.FaultUnauthorized
	case code == http.StatusForbidden:
		f.code = domain.FaultBlocked
	case code == http.StatusConflict:
		f.code = domain.FaultConflict
	case code == http.StatusTooManyRequests:
		f.code, f.retryAfter = domain.FaultRateLimited, retryAfter(ans)
	case code == http.StatusBadRequest && ans != nil && chatGone(ans.Description):
		f.code = domain.FaultBlocked
	case code >= 400 && code <= 499:
		f.code = domain.FaultRejected
	}
	f.ambiguous = f.code == domain.FaultUnavailable
	return f
}

// chatGone reports whether the description of a bad request says that the
// chat does not exist for the bot. It is the only text of the provider
// the adapter reads a meaning from.
func chatGone(description string) bool {
	return strings.Contains(strings.ToLower(description), "chat not found")
}

// retryAfter returns the wait a 429 asks for, within the bounds, and the
// default when the answer names none.
func retryAfter(ans *answer) time.Duration {
	if ans == nil || ans.Parameters.RetryAfter < 1 {
		return defaultRetryAfter
	}
	return time.Duration(min(ans.Parameters.RetryAfter, int64(maxRetryAfter/time.Second))) * time.Second
}

// unmarshal decodes JSON of the provider. A string that is not valid
// UTF-8 is read with U+FFFD in place of what is invalid, and a repeated
// name of an object member is allowed, so one odd update does not make a
// whole answer unreadable. A member the adapter does not know is skipped.
func unmarshal(in []byte, out any) error {
	return json.Unmarshal(in, out, jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))
}
