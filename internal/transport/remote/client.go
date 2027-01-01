package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ErrAccess ends a lost grant. ErrAuthority means stop replay and
// require an explicit choice of binding, even with a valid token.
var (
	ErrAccess    = errors.New("remote access revoked")
	ErrAuthority = errors.New("workspace authority changed")
)

// Client speaks version 1 from an owner device. No cookie jar, proxies
// or redirects. The token can only go to the explicitly selected origin.
type Client struct {
	origin, token string
	http          *http.Client
}

func parseOrigin(origin string) (*url.URL, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host {
		return nil, errors.New("configure the public HTTPS origin without a path")
	}
	return u, nil
}

// NewClient defaults to the system trust store.
func NewClient(origin, token string, roots *x509.CertPool) (*Client, error) {
	if _, err := parseOrigin(origin); err != nil {
		return nil, err
	}
	if token == "" {
		return nil, ErrAccess
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}, IdleConnTimeout: time.Minute,
		MaxIdleConnsPerHost: 2, MaxConnsPerHost: 4, MaxResponseHeaderBytes: 32 << 10,
	}
	return &Client{origin: origin, token: token, http: &http.Client{
		Transport: tr, Timeout: 25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Close releases any idle TLS connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) request(ctx context.Context, path, pin string, body []byte) (*http.Response, error) {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if pin != "" {
		req.Header.Set(authorityHeader, pin)
	}
	if body != nil {
		req.Header.Set("Content-Type", jsonType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	closeErr := resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errors.Join(ErrAccess, closeErr)
	case http.StatusConflict:
		return nil, errors.Join(ErrAuthority, closeErr)
	default:
		return nil, errors.Join(errors.New("remote request failed: "+http.StatusText(resp.StatusCode)), closeErr)
	}
}

func readJSON(r *http.Response, result any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 2*ipc.MaxFrameSize+1))
	if closeErr := errors.Join(err, r.Body.Close()); closeErr != nil {
		return closeErr
	}
	if len(body) > 2*ipc.MaxFrameSize {
		return errors.New("response exceeds the client limit")
	}
	return json.Unmarshal(body, result)
}

// Hello refreshes the grant before each reconciliation.
func (c *Client) Hello(ctx context.Context) (Hello, error) {
	resp, err := c.request(ctx, "/api/v1/hello", "", nil)
	if err != nil {
		return Hello{}, err
	}
	var h Hello
	err = readJSON(resp, &h)
	return h, err
}

// Call returns the exact core result or a structured command error.
func (c *Client) Call(ctx context.Context, h Hello, cmd Command) (jsontext.Value, error) {
	body, err := json.Marshal(cmd)
	if err != nil {
		return nil, err
	}
	resp, err := c.request(ctx, "/api/v1/command", authority(h.ServerID, h.Epoch), body)
	if err != nil {
		return nil, err
	}
	var response Response
	if readErr := readJSON(resp, &response); readErr != nil {
		return nil, readErr
	}
	if response.Error != nil {
		return nil, &local.CallError{Method: cmd.Method, Err: *response.Error}
	}
	if len(response.Result) == 0 {
		return nil, errors.New("missing command result")
	}
	return response.Result, nil
}

// Download returns the cursor of the transferred database. A caller
// verifies its contents and binding before publishing it.
func (c *Client) Download(ctx context.Context, h Hello, w io.Writer) (int64, error) {
	resp, err := c.request(ctx, snapshotPath, authority(h.ServerID, h.Epoch), nil)
	if err != nil {
		return 0, err
	}
	seq, err := strconv.ParseInt(resp.Header.Get(seqHeader), 10, 64)
	if err != nil || seq < 0 || resp.Header.Get("Content-Type") != "application/vnd.sqlite3" {
		return 0, errors.Join(errors.New("invalid replica response"), resp.Body.Close())
	}
	const limit = 2 << 30
	size, copyErr := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if size > limit {
		copyErr = errors.New("replica exceeds two GiB")
	}
	return seq, errors.Join(copyErr, resp.Body.Close())
}
