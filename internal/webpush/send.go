package webpush

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	push "github.com/SherClockHolmes/webpush-go"
)

func validPair(private, public string) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(private)
	if err != nil {
		return false
	}
	key, err := ecdh.P256().NewPrivateKey(raw)
	return err == nil && base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()) == public
}

// Only the browser vendors' HTTPS services. Never follow a redirect,
// accept an arbitrary origin, or issue a test request to a supplied URL.
func validSubscription(sub push.Subscription) bool {
	if len(sub.Endpoint) > 4096 || len(sub.Keys.Auth) != 22 || len(sub.Keys.P256dh) != 87 {
		return false
	}
	u, err := url.ParseRequestURI(sub.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || strings.Contains(sub.Endpoint, "#") || len(u.Path) < 2 {
		return false
	}
	switch u.Host {
	case "fcm.googleapis.com", "updates.push.services.mozilla.com", "web.push.apple.com":
	default:
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(sub.Keys.P256dh)
	if err != nil {
		return false
	}
	if _, err = ecdh.P256().NewPublicKey(raw); err != nil {
		return false
	}
	auth, err := base64.RawURLEncoding.Strict().DecodeString(sub.Keys.Auth)
	return err == nil && len(auth) == 16
}

type notice struct {
	Kind    string `json:"kind"`
	Receipt string `json:"receipt,omitzero"`
}

func (s *Service) send(ctx context.Context, data state, d device, n notice) error {
	body, err := json.Marshal(n)
	if err != nil || !validSubscription(d.Subscription) {
		return errInvalid
	}
	client := s.client
	if client == nil {
		client = &http.Client{
			Timeout:       6 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	req, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	response, err := push.SendNotificationWithContext(req, body, &d.Subscription, &push.Options{
		HTTPClient: client, Subscriber: s.Origin, VAPIDPrivateKey: data.Private, VAPIDPublicKey: data.Public, Topic: n.Receipt, TTL: 300,
	})
	if err != nil {
		return errUnavailable
	}
	if closeErr := response.Body.Close(); closeErr != nil {
		return errUnavailable
	}
	switch response.StatusCode {
	case http.StatusCreated, http.StatusAccepted, http.StatusOK:
		return nil
	case http.StatusGone, http.StatusNotFound:
		return errExpired
	case http.StatusTooManyRequests, http.StatusRequestTimeout:
		return errRetry
	default:
		if response.StatusCode >= 500 {
			return errRetry
		}
		return errInvalid
	}
}
