package slack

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

const maxBody = 4 << 20

type result struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

func (r *result) status() *result { return r }

func (a *Adapter) call(
	ctx context.Context, token contract.Secret, verb, method string, query url.Values, out interface{ status() *result },
) error {
	endpoint := url.URL{Scheme: "https", Host: apiHost, Path: "/api/" + method, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, verb, endpoint.String(), http.NoBody)
	if err != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("could not build the Slack request"))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+string(token.Reveal()))
	if verb == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return contract.Fail(contract.ClassTransient, errors.New("the Slack request failed"))
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return contract.Fail(contract.ClassTransient, errors.New("the Slack response was interrupted"))
	}
	if resp.StatusCode != http.StatusOK {
		return httpFailure(resp)
	}
	if len(raw) > maxBody || json.Unmarshal(raw, out) != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("invalid or oversized Slack response"))
	}
	if !out.status().OK {
		return slackFailure(out.status().Error, resp.Header)
	}
	return nil
}

func httpFailure(resp *http.Response) error {
	code := resp.StatusCode
	cause := errors.New("Slack returned HTTP " + strconv.Itoa(code))
	switch {
	case code == http.StatusTooManyRequests:
		return contract.RateLimited(waitHint(resp.Header), cause)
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

func slackFailure(code string, headers http.Header) error {
	switch code {
	case "ratelimited":
		return contract.RateLimited(waitHint(headers), errors.New("the Slack read was rate limited"))
	case "invalid_cursor":
		return contract.Fail(contract.ClassCursorExpired, errors.New("the Slack cursor was rejected"))
	case "invalid_auth", "token_expired", "token_revoked", "account_inactive", "not_authed":
		return contract.Fail(contract.ClassNeedsUserAction, errors.New("the Slack token was refused"))
	case "missing_scope", "channel_not_found", "thread_not_found", "not_in_channel", "no_permission", "team_access_not_granted":
		return contract.Fail(contract.ClassAccessDenied, errors.New("the Slack conversation is unavailable to this account"))
	case "internal_error", "fatal_error", "service_unavailable", "request_timeout":
		return contract.Fail(contract.ClassTransient, errors.New("the Slack read did not complete"))
	default:
		return contract.Fail(contract.ClassMalformed, errors.New("the Slack read was rejected"))
	}
}

func waitHint(h http.Header) time.Duration {
	if seconds, err := strconv.ParseInt(h.Get("Retry-After"), 10, 32); err == nil && seconds > 0 {
		return min(time.Duration(seconds)*time.Second, contract.MaxRetryAfter)
	}
	return 0
}
