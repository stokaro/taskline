package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

func newClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type graphqlRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type graphqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Extensions struct {
			Code string `json:"code"`
		} `json:"extensions"`
	} `json:"errors"`
}

func (a *Adapter) query(ctx context.Context, token contract.Secret, query string, vars map[string]any, out any) error {
	payload, err := json.Marshal(graphqlRequest{Query: query, Variables: vars})
	if err != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("could not encode the Linear query"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("could not create the Linear request"))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+string(token.Reveal()))
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return contract.Fail(contract.ClassTransient, errors.New("the Linear request failed"))
	}
	return decode(resp, out)
}

func decode(resp *http.Response, out any) error {
	const limit = 4 << 20
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return contract.Fail(contract.ClassTransient, errors.New("the Linear response was interrupted"))
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadRequest {
		return httpFailure(resp)
	}
	var parsed graphqlResponse
	if len(raw) > limit || json.Unmarshal(raw, &parsed) != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("invalid or oversized Linear response"))
	}
	for i := range parsed.Errors {
		if parsed.Errors[i].Extensions.Code == "RATELIMITED" {
			return contract.RateLimited(retryHint(resp.Header), errors.New("the Linear query was rate limited"))
		}
	}
	// Even usable data shares the failed page's cursor. Retrying from the
	// previous committed position keeps partially authorized reads invisible.
	if len(parsed.Errors) != 0 || resp.StatusCode != http.StatusOK || len(parsed.Data) == 0 ||
		bytes.Equal(parsed.Data, []byte("null")) || json.Unmarshal(parsed.Data, out) != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("the Linear query did not return a complete result"))
	}
	return nil
}

func httpFailure(resp *http.Response) error {
	code := resp.StatusCode
	cause := errors.New("Linear returned HTTP " + strconv.Itoa(code))
	switch {
	case code == http.StatusTooManyRequests:
		return contract.RateLimited(retryHint(resp.Header), cause)
	case code == http.StatusUnauthorized:
		return contract.Fail(contract.ClassNeedsUserAction, cause)
	case code == http.StatusForbidden || code == http.StatusNotFound ||
		code >= http.StatusMultipleChoices && code < http.StatusBadRequest:
		return contract.Fail(contract.ClassAccessDenied, cause)
	case code >= http.StatusInternalServerError:
		return contract.Fail(contract.ClassTransient, cause)
	default:
		return contract.Fail(contract.ClassMalformed, cause)
	}
}

func retryHint(headers http.Header) time.Duration {
	seconds, err := strconv.ParseInt(headers.Get("Retry-After"), 10, 32)
	if err != nil || seconds < 1 {
		return 0
	}
	return min(time.Duration(seconds)*time.Second, contract.MaxRetryAfter)
}
