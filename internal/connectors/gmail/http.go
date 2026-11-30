package gmail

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

const responseLimit = 1 << 20

var (
	errInvalidPage = errors.New("the Gmail page was rejected")
	errMissing     = errors.New("the Gmail object was not found")
)

func (a *Adapter) get(ctx context.Context, token contract.Secret, path string, query url.Values, out any) error {
	endpoint := url.URL{Scheme: "https", Host: apiHost, Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), http.NoBody)
	if err != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("could not build the Gmail request"))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+string(token.Reveal()))
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return contract.Fail(contract.ClassTransient, errors.New("the Gmail request failed"))
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return contract.Fail(contract.ClassTransient, errors.New("the Gmail response was interrupted"))
	}
	if resp.StatusCode != http.StatusOK {
		return gmailError(resp, raw)
	}
	if len(raw) > responseLimit || json.Unmarshal(raw, out) != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("invalid or oversized Gmail response"))
	}
	return nil
}

func gmailError(resp *http.Response, raw []byte) error {
	code := resp.StatusCode
	cause := errors.New("Gmail returned HTTP " + strconv.Itoa(code))
	switch {
	case code == http.StatusTooManyRequests || code == http.StatusForbidden && quotaExceeded(raw):
		return contract.RateLimited(retryAfter(resp.Header), cause)
	case code == http.StatusUnauthorized:
		return contract.Fail(contract.ClassNeedsUserAction, cause)
	case code == http.StatusBadRequest:
		return contract.Fail(contract.ClassMalformed, errInvalidPage)
	case code == http.StatusNotFound:
		return contract.Fail(contract.ClassAccessDenied, errMissing)
	case code == http.StatusForbidden || code >= http.StatusMultipleChoices && code < http.StatusBadRequest:
		return contract.Fail(contract.ClassAccessDenied, cause)
	case code >= http.StatusInternalServerError:
		return contract.Fail(contract.ClassTransient, cause)
	default:
		return contract.Fail(contract.ClassMalformed, cause)
	}
}

func quotaExceeded(raw []byte) bool {
	var status struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if len(raw) > responseLimit || json.Unmarshal(raw, &status) != nil {
		return false
	}
	for _, fault := range status.Error.Errors {
		switch fault.Reason {
		case "rateLimitExceeded", "userRateLimitExceeded", "dailyLimitExceeded":
			return true
		}
	}
	return false
}

func retryAfter(h http.Header) time.Duration {
	value := h.Get("Retry-After")
	if seconds, err := strconv.ParseInt(value, 10, 32); err == nil && seconds > 0 {
		return min(time.Duration(seconds)*time.Second, contract.MaxRetryAfter)
	}
	then, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	now, err := http.ParseTime(h.Get("Date"))
	if err != nil {
		return 0
	}
	return min(max(0, then.Sub(now)), contract.MaxRetryAfter)
}
