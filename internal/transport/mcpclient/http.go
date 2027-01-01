package mcpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxInspectionResponse = 2 << 20

// ErrAuthorizationRequired means the endpoint challenged the inspection.
var ErrAuthorizationRequired = errors.New("the MCP endpoint requires authorization")

// InspectHTTP inspects a selected HTTPS endpoint using Streamable HTTP.
// It requests no client capabilities and never follows an HTTP redirect.
func InspectHTTP(ctx context.Context, endpoint string) (Inspection, error) {
	return inspectHTTP(ctx, endpoint, http.DefaultTransport)
}

func inspectHTTP(ctx context.Context, endpoint string, httpTransport http.RoundTripper) (Inspection, error) {
	return httpSession(ctx, endpoint, httpTransport, nil)
}

func httpSession(ctx context.Context, endpoint string, httpTransport http.RoundTripper, call *readCall) (Inspection, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.ForceQuery ||
		u.RawQuery != "" || strings.Contains(endpoint, "#") {
		return Inspection{}, errors.New("select an HTTPS MCP endpoint without credentials, a query or a fragment")
	}
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	state := &inspectionHTTPTransport{base: httpTransport}
	client := &http.Client{Transport: state, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	out, timedOut, err := inspectHTTPVersion(ctx, u.String(), client, modernProtocol, call)
	if timedOut && ctx.Err() == nil && !state.authorizationRequired.Load() {
		out, _, err = inspectHTTPVersion(ctx, u.String(), client, legacyProtocol, call)
	}
	if err != nil && state.authorizationRequired.Load() {
		return Inspection{}, ErrAuthorizationRequired
	}
	return out, err
}

func inspectHTTPVersion(
	ctx context.Context, endpoint string, client *http.Client, version string, call *readCall,
) (out Inspection, timedOut bool, err error) {
	base := &mcpsdk.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: 512 << 10,
	}
	transport := &negotiatedTransport{base: base, legacy: version == legacyProtocol}
	connectCtx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	session, err := inspectionClient().Connect(connectCtx, transport, &mcpsdk.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		timedOut = version == modernProtocol && connectCtx.Err() == context.DeadlineExceeded && transport.unanswered()
		return Inspection{}, timedOut, errors.New("the MCP endpoint did not establish a supported session")
	}
	defer func() {
		if closeErr := session.Close(); closeErr != nil && err == nil {
			out, err = Inspection{}, errors.New("could not close the MCP session")
		}
	}()
	return transport.describeSession(ctx, session, call)
}

type inspectionHTTPTransport struct {
	base                  http.RoundTripper
	authorizationRequired atomic.Bool
}

func (t *inspectionHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		t.authorizationRequired.Store(true)
	}
	if res.ContentLength > maxInspectionResponse {
		return nil, errors.Join(errors.New("the MCP response exceeded its limit"), res.Body.Close())
	}
	res.Body = inspectionResponseBody{Reader: io.LimitReader(res.Body, maxInspectionResponse), Closer: res.Body}
	return res, nil
}

type inspectionResponseBody struct {
	io.Reader
	io.Closer
}
