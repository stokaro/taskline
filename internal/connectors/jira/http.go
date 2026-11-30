package jira

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

const maxBody = 8 << 20

var errBadRequest = errors.New("the Jira search arguments were rejected")

func (a *Adapter) get(ctx context.Context, token contract.Secret, path string, query url.Values, out any) error {
	endpoint := url.URL{Scheme: "https", Host: apiHost, Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), http.NoBody)
	if err != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("could not build the Jira request"))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+string(token.Reveal()))
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return contract.Fail(contract.ClassTransient, errors.New("the Jira request failed"))
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return contract.Fail(contract.ClassTransient, errors.New("the Jira response was interrupted"))
	}
	if resp.StatusCode != http.StatusOK {
		return responseError(resp)
	}
	if len(raw) > maxBody || json.Unmarshal(raw, out) != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("invalid or oversized Jira response"))
	}
	return nil
}

func responseError(resp *http.Response) error {
	code := resp.StatusCode
	cause := errors.New("the Jira server returned HTTP " + strconv.Itoa(code))
	switch {
	case code == http.StatusTooManyRequests:
		seconds, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 32)
		if err != nil {
			seconds = 0
		}
		return contract.RateLimited(min(time.Duration(max(0, seconds))*time.Second, contract.MaxRetryAfter), cause)
	case code == http.StatusUnauthorized:
		return contract.Fail(contract.ClassNeedsUserAction, cause)
	case code == http.StatusBadRequest:
		return contract.Fail(contract.ClassMalformed, errBadRequest)
	case code == http.StatusForbidden || code == http.StatusNotFound ||
		code >= http.StatusMultipleChoices && code < http.StatusBadRequest:
		return contract.Fail(contract.ClassAccessDenied, cause)
	case code >= http.StatusInternalServerError:
		return contract.Fail(contract.ClassTransient, cause)
	default:
		return contract.Fail(contract.ClassMalformed, cause)
	}
}
