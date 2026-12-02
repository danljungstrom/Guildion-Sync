package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/secrets"
)

func TestNormalizeSite(t *testing.T) {
	good := map[string]string{
		"https://myguild.guildion.com":                 "https://myguild.guildion.com",
		"  https://MyGuild.Guildion.com/settings?x=1 ": "https://myguild.guildion.com",
		"myguild.guildion.com":                         "https://myguild.guildion.com",
		"myguild.dev.guildion.com/":                    "https://myguild.dev.guildion.com",
		"http://localhost:3000/":                       "http://localhost:3000",
		"http://127.0.0.1:8080":                        "http://127.0.0.1:8080",
		"http://[::1]:8080":                            "http://[::1]:8080",
	}
	for in, want := range good {
		if got, err := NormalizeSite(in); err != nil || got != want {
			t.Errorf("NormalizeSite(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "   ", "http://myguild.guildion.com", "ftp://x.example", "https://user:pw@x.example", "https://", "://nope", "http://127.0.0.1.evil.example"} {
		if got, err := NormalizeSite(in); err == nil {
			t.Errorf("NormalizeSite(%q) = %q, want an error", in, got)
		}
	}
}

func TestLink(t *testing.T) {
	const token = "tok_LINKSECRET_0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != LinkPath || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request %s %s (%s)", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("link must not send an Authorization header")
		}
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "guildion-sync/") {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		var req LinkRequest
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &req)
		switch req.Code {
		case "GOOD-CODE":
			if req.Label != "my pc" {
				t.Errorf("label = %q", req.Label)
			}
			io.WriteString(w, `{"success":true,"data":{"token":"`+token+`","guild":{"name":"Test Guild","realm":"Testrealm","slug":"test","siteUrl":"https://test.guildion.com"}}}`)
		case "EMPTY":
			io.WriteString(w, `{"success":true,"data":{}}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"success":false,"error":"That code is not valid or has expired.","code":"invalid_code"}`)
		}
	}))
	defer srv.Close()
	c := New("test")

	res, err := c.Link(context.Background(), srv.URL, "  GOOD-CODE ", "my pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Token.Reveal() != token || res.Guild.Name != "Test Guild" || res.Guild.Realm != "Testrealm" || res.Guild.Slug != "test" {
		t.Errorf("result = %+v", res)
	}
	if strings.Contains(strings.Join([]string{res.Token.String(), (&LinkResult{Token: res.Token}).Token.GoString()}, " "), "LINKSECRET") {
		t.Error("token printed")
	}

	_, err = c.Link(context.Background(), srv.URL, "OLD-CODE", "my pc")
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != 400 || apiErr.Code != "invalid_code" || !strings.Contains(err.Error(), "not valid or has expired") {
		t.Errorf("err = %v", err)
	}
	if _, err = c.Link(context.Background(), srv.URL, "EMPTY", "x"); err == nil {
		t.Error("an answer without a token must be an error")
	}
}

func TestUploadErrorsCarryStatusCodeAndRetryAfter(t *testing.T) {
	const token = "tok_UPLOADSECRET_0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("case") {
		default:
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			// A server echoing the bearer token must not get it into our error text.
			io.WriteString(w, `{"success":false,"error":"Slow down, `+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`","code":"rate_limited"}`)
		}
	}))
	defer srv.Close()
	_, err := New("test").Upload(context.Background(), srv.URL, secrets.NewToken(token), UploadRequest{ID: "a", Kind: "raid", Data: "GM1:x"})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != 429 || apiErr.Code != "rate_limited" || apiErr.RetryAfter != 2*time.Minute {
		t.Fatalf("err = %#v", err)
	}
	if strings.Contains(err.Error(), "UPLOADSECRET") || !strings.Contains(err.Error(), secrets.Masked) {
		t.Errorf("error text leaks or lost the mask: %v", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	const token = "tok_REDIRECTSECRET_0123456789"
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("request followed a redirect to another host (Authorization %q)", r.Header.Get("Authorization"))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+UploadPath, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	_, err := New("test").Upload(context.Background(), srv.URL, secrets.NewToken(token), UploadRequest{ID: "a", Kind: "raid", Data: "GM1:x"})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v", err)
	}
}

func TestNetworkErrorDoesNotLeakToken(t *testing.T) {
	const token = "tok_NETSECRET_0123456789"
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	_, err := New("test").Upload(context.Background(), url, secrets.NewToken(token), UploadRequest{ID: "a", Kind: "raid", Data: "GM1:x"})
	if err == nil || strings.Contains(err.Error(), "NETSECRET") {
		t.Fatalf("err = %v", err)
	}
	var apiErr *Error
	if errors.As(err, &apiErr) {
		t.Errorf("a connection failure is not an API error: %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	if retryAfter("") != 0 || retryAfter("soon") != 0 || retryAfter("-5") != 0 {
		t.Error("bad values must be 0")
	}
	if retryAfter(" 30 ") != 30*time.Second {
		t.Error("seconds")
	}
	if d := retryAfter(time.Now().Add(90 * time.Second).UTC().Format(http.TimeFormat)); d < 80*time.Second || d > 91*time.Second {
		t.Errorf("date form = %v", d)
	}
}
