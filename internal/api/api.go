// Package api is the whole of what the app knows about the Guildion web
// app's sync API. docs/API.md describes the same contract in prose; the two
// must change together.
//
//	POST <site>/api/sync/link     {code, label}                  -> {token, guild}
//	POST <site>/api/sync/upload   {id, kind, guild, realm, data} -> {status}
//
// Every response is the site's envelope:
//
//	{"success": true,  "data": {...}}
//	{"success": false, "error": "<user-safe message>", "code": "<ERROR_CODE>"}
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/secrets"
)

// Paths of the two endpoints, relative to the guild site URL.
const (
	LinkPath   = "/api/sync/link"
	UploadPath = "/api/sync/upload"
)

// Upload statuses the server answers with on 200.
const (
	StatusAccepted  = "accepted"
	StatusDuplicate = "duplicate"
)

// Error codes the app knows by name. It acts on the HTTP status alone; codes
// only pick a clearer line of text.
const (
	CodeGuildMismatch = "guild_mismatch"
)

// maxResponse bounds how much of a response body is read.
const maxResponse = 1 << 20

// LinkRequest is the body of POST /api/sync/link.
type LinkRequest struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// LinkedGuild describes the guild a token belongs to.
type LinkedGuild struct {
	Name    string `json:"name"`  // in-game guild name
	Realm   string `json:"realm"` // in-game realm
	Slug    string `json:"slug"`
	SiteURL string `json:"siteUrl"`
}

// LinkResult is the data of a successful link.
type LinkResult struct {
	Token secrets.Token
	Guild LinkedGuild
}

// UploadRequest is the body of POST /api/sync/upload: one outbox entry.
type UploadRequest struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Guild string `json:"guild"`
	Realm string `json:"realm"`
	Data  string `json:"data"`
	Via   string `json:"via,omitempty"` // raid: the guildie whose addon handed it over
}

// Error is a response the server (or something in front of it) refused with.
type Error struct {
	HTTPStatus int
	Code       string        // the envelope's code, "" when the body was no envelope
	Message    string        // the envelope's user-safe message, or a generic one
	RetryAfter time.Duration // from a Retry-After header, 0 when absent
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s (HTTP %d, %s)", e.Message, e.HTTPStatus, e.Code)
	}
	return fmt.Sprintf("%s (HTTP %d)", e.Message, e.HTTPStatus)
}

// Client talks to guild sites.
type Client struct {
	HTTP      *http.Client
	UserAgent string
}

// New returns a client with sane timeouts that never follows redirects: a
// token must only ever go to the host it was issued by.
func New(version string) *Client {
	return &Client{
		HTTP: &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		UserAgent: "guildion-sync/" + version,
	}
}

// NormalizeSite turns what a user typed into a site base URL: scheme + host,
// no path. https is required, except for loopback addresses (development).
func NormalizeSite(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("enter the guild site address, e.g. https://myguild.guildion.com")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("that is not a web address; it should look like https://myguild.guildion.com")
	}
	if u.User != nil {
		return "", errors.New("the guild site address must not contain a user name or password")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	switch scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return "", errors.New("the guild site address must start with https://")
		}
	default:
		return "", errors.New("the guild site address must start with https://")
	}
	return scheme + "://" + host, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Link exchanges a one-time code for a long-lived token.
func (c *Client) Link(ctx context.Context, site, code, label string) (*LinkResult, error) {
	var data struct {
		Token string      `json:"token"`
		Guild LinkedGuild `json:"guild"`
	}
	err := c.post(ctx, site+LinkPath, secrets.Token{}, LinkRequest{Code: strings.TrimSpace(code), Label: label}, &data)
	if err != nil {
		return nil, err
	}
	if data.Token == "" || data.Guild.Name == "" {
		return nil, errors.New("the guild site answered without a token or guild name; is the address right?")
	}
	return &LinkResult{Token: secrets.NewToken(data.Token), Guild: data.Guild}, nil
}

// Upload sends one entry and returns StatusAccepted or StatusDuplicate.
func (c *Client) Upload(ctx context.Context, site string, token secrets.Token, req UploadRequest) (string, error) {
	var data struct {
		Status string `json:"status"`
	}
	if err := c.post(ctx, site+UploadPath, token, req, &data); err != nil {
		return "", err
	}
	if data.Status != StatusAccepted && data.Status != StatusDuplicate {
		return "", fmt.Errorf("the guild site answered with an unknown status %q", data.Status)
	}
	return data.Status, nil
}

type envelope struct {
	Success *bool           `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
	Code    string          `json:"code"`
}

func (c *Client) post(ctx context.Context, endpoint string, token secrets.Token, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	if !token.Empty() {
		req.Header.Set("Authorization", "Bearer "+token.Reveal())
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// *url.Error carries the URL and the cause, never headers; redact
		// anyway so a token can not surface whatever a transport does.
		return errors.New(token.Redact(err.Error()))
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return errors.New(token.Redact(err.Error()))
	}
	var env envelope
	isEnvelope := json.Unmarshal(payload, &env) == nil && env.Success != nil

	if resp.StatusCode < 200 || resp.StatusCode > 299 || (isEnvelope && !*env.Success) {
		apiErr := &Error{HTTPStatus: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
		if isEnvelope {
			apiErr.Code = env.Code
			apiErr.Message = token.Redact(strings.TrimSpace(env.Error))
		}
		if apiErr.Message == "" {
			apiErr.Message = genericMessage(resp.StatusCode)
		}
		if len(apiErr.Message) > 300 {
			apiErr.Message = apiErr.Message[:300]
		}
		return apiErr
	}
	if !isEnvelope {
		return errors.New("the guild site did not answer in the expected format; is the address right?")
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return errors.New("the guild site's answer could not be read")
	}
	return nil
}

func genericMessage(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "the guild site no longer accepts this app's token"
	case status == http.StatusForbidden:
		return "your account is missing the permission for this upload"
	case status == http.StatusNotFound:
		return "the guild site has no sync API at this address"
	case status == http.StatusTooManyRequests:
		return "the guild site asked the app to slow down"
	case status >= 500:
		return "the guild site had an internal error"
	case status >= 300 && status < 400:
		return "the guild site redirected the request; check the address"
	default:
		return "the guild site refused the request"
	}
}

// retryAfter reads a Retry-After header: seconds or an HTTP date.
func retryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(h); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(h); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
}
