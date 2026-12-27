package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

const maxResponseBytes = 16 << 20

func (a *Adapter) get(
	ctx context.Context, token contract.Secret, path string, query url.Values, tag string, out any,
) (http.Header, bool, error) {
	endpoint := url.URL{Scheme: "https", Host: apiHost, Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), http.NoBody)
	if err != nil {
		return nil, false, contract.Fail(contract.ClassMalformed, errors.New("could not build the GitHub request"))
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-Github-Api-Version", "2022-11-28")
	return a.send(req, token, tag, out)
}

func (a *Adapter) send(req *http.Request, token contract.Secret, tag string, out any) (http.Header, bool, error) {
	req.Header.Set("Authorization", "Bearer "+string(token.Reveal()))
	if tag != "" {
		req.Header.Set("If-None-Match", tag)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, false, req.Context().Err()
		}
		return nil, false, contract.Fail(contract.ClassTransient, errors.New("the GitHub request failed"))
	}
	unchanged := tag != "" && resp.StatusCode == http.StatusNotModified
	var readErr error
	if !unchanged {
		readErr = responseError(resp)
		if readErr == nil {
			readErr = decodeResponse(resp.Body, out)
		}
	}
	closeErr := resp.Body.Close()
	if readErr != nil {
		return nil, false, readErr
	}
	if closeErr != nil {
		return nil, false, contract.Fail(contract.ClassTransient, errors.New("could not close the GitHub response"))
	}
	return resp.Header, unchanged, nil
}

func decodeResponse(body io.Reader, out any) error {
	raw, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return contract.Fail(contract.ClassTransient, errors.New("the GitHub response was interrupted"))
	}
	if len(raw) > maxResponseBytes || json.Unmarshal(raw, out) != nil {
		return contract.Fail(contract.ClassMalformed, errors.New("invalid or oversized GitHub JSON response"))
	}
	return nil
}

func responseError(resp *http.Response) error {
	code := resp.StatusCode
	if code == http.StatusOK {
		return nil
	}
	cause := errors.New("GitHub returned HTTP " + strconv.Itoa(code))
	switch {
	case code == http.StatusTooManyRequests || code == http.StatusForbidden &&
		(resp.Header.Get("X-Ratelimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""):
		return contract.RateLimited(retryHint(resp.Header), cause)
	case code == http.StatusUnauthorized:
		return contract.Fail(contract.ClassNeedsUserAction, cause)
	case code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusGone ||
		code >= http.StatusMultipleChoices && code < http.StatusBadRequest:
		return contract.Fail(contract.ClassAccessDenied, cause)
	case code >= http.StatusInternalServerError:
		return contract.Fail(contract.ClassTransient, cause)
	default:
		return contract.Fail(contract.ClassMalformed, cause)
	}
}

func retryHint(headers http.Header) time.Duration {
	if wait := contract.RetrySeconds(headers.Get("Retry-After")); wait > 0 {
		return wait
	}
	// GitHub reports the reset in Unix seconds. Its HTTP Date provides the
	// reference clock so differences on the local machine do not affect
	// rate-limit accounting.
	reset, err := strconv.ParseInt(headers.Get("X-Ratelimit-Reset"), 10, 64)
	if err != nil {
		return 0
	}
	date, err := http.ParseTime(headers.Get("Date"))
	if err != nil {
		return 0
	}
	return min(contract.MaxRetryAfter, max(0, time.Unix(reset, 0).Sub(date)))
}

func nextPage(headers []string, path string, current int) (contract.Cursor, error) {
	const relation = `; rel="next"`
	var next contract.Cursor
	for _, header := range headers {
		for field := range strings.SplitSeq(header, ",") {
			link, found := strings.CutSuffix(strings.TrimSpace(field), relation)
			if !found {
				continue
			}
			u, ok := parseLink(link, path)
			if !ok || next != "" {
				return "", contract.Fail(contract.ClassMalformed, errors.New("invalid GitHub pagination link"))
			}
			n, err := strconv.Atoi(u.Query().Get("page"))
			if err != nil || n < 2 || n-1 != current {
				return "", contract.Fail(contract.ClassMalformed, errors.New("nonsequential GitHub pagination"))
			}
			next = contract.Cursor(strconv.Itoa(n))
		}
	}
	return next, nil
}

func parseLink(link, path string) (*url.URL, bool) {
	target, ok := strings.CutPrefix(link, "<")
	if !ok {
		return nil, false
	}
	target, ok = strings.CutSuffix(target, ">")
	if !ok {
		return nil, false
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Host != apiHost || u.User != nil || u.Fragment != "" {
		return nil, false
	}
	if u.Path == path {
		return u, true
	}
	idPath, ok := strings.CutPrefix(u.Path, "/repositories/")
	if !ok {
		return nil, false
	}
	id, suffix, ok := strings.Cut(idPath, "/")
	number, err := strconv.ParseInt(id, 10, 64)
	return u, ok && err == nil && number > 0 && suffix == "issues"
}
