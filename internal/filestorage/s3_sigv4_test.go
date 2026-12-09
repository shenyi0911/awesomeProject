package filestorage

import (
	"context"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestURIEncode(t *testing.T) {
	tests := []struct {
		in, want string
		slash    bool
	}{
		{in: "my bucket", want: "my%20bucket", slash: true},
		{in: "a/b", want: "a/b", slash: false},
		{in: "a/b", want: "a%2Fb", slash: true},
		{in: "azAZ09-._~", want: "azAZ09-._~", slash: true},
		{in: "中文", want: "%E4%B8%AD%E6%96%87", slash: true},
	}
	for _, tc := range tests {
		if got := uriEncode(tc.in, tc.slash); got != tc.want {
			t.Errorf("uriEncode(%q, %v) = %q, want %q", tc.in, tc.slash, got, tc.want)
		}
	}
}

func TestCanonicalQuery(t *testing.T) {
	q := url.Values{}
	q.Set("X-Amz-Date", "20260101T000000Z")
	q.Add("key", "v2")
	q.Add("key", "v1")
	q.Set("Alpha", "a b")
	got := canonicalQuery(q)
	want := "Alpha=a%20b&X-Amz-Date=20260101T000000Z&key=v1&key=v2"
	if got != want {
		t.Fatalf("canonicalQuery = %q, want %q", got, want)
	}
	if canonicalQuery(nil) != "" {
		t.Fatal("canonicalQuery(nil) must be empty")
	}
}

func TestCanonicalHeaderBlock(t *testing.T) {
	canonical, signed := canonicalHeaderBlock(map[string]string{
		"X-Amz-Date": "20260101T000000Z",
		"Host":       "example.com",
	})
	if canonical != "host:example.com\nx-amz-date:20260101T000000Z\n" {
		t.Fatalf("canonical headers = %q", canonical)
	}
	if signed != "host;x-amz-date" {
		t.Fatalf("signed headers = %q", signed)
	}
}

func TestObjectPath(t *testing.T) {
	s := &s3FileStorage{bucket: "my bucket"}
	if got := s.objectPath(""); got != "/my%20bucket" {
		t.Fatalf("objectPath(\"\") = %q", got)
	}
	if got := s.objectPath("dir/a b.txt"); got != "/my%20bucket/dir/a%20b.txt" {
		t.Fatalf("objectPath = %q", got)
	}
}

func TestNormalizeEndpoint(t *testing.T) {
	u, err := normalizeEndpoint("127.0.0.1:9000", false)
	if err != nil || u.String() != "http://127.0.0.1:9000" {
		t.Fatalf("normalizeEndpoint = %v, %v", u, err)
	}
	u, err = normalizeEndpoint("127.0.0.1:9000", true)
	if err != nil || u.Scheme != "https" {
		t.Fatalf("normalizeEndpoint = %v, %v; want https", u, err)
	}
	u, err = normalizeEndpoint("https://s3.example.com:9443", false)
	if err != nil || u.String() != "https://s3.example.com:9443" {
		t.Fatalf("full URL must win over useSSL: %v, %v", u, err)
	}
	for _, bad := range []string{"", "http://", "http://host/path", "://host"} {
		if _, err := normalizeEndpoint(bad, false); err == nil {
			t.Errorf("normalizeEndpoint(%q) should fail", bad)
		}
	}
}

func TestPresignURLShape(t *testing.T) {
	s := &s3FileStorage{
		base:      &url.URL{Scheme: "http", Host: "127.0.0.1:9000"},
		accessKey: "AKID",
		secretKey: "SECRET",
		bucket:    "bucket",
	}
	raw, err := s.PresignURL(context.Background(), "dir/a b.txt", 10*time.Minute)
	if err != nil {
		t.Fatalf("PresignURL failed: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("PresignURL returned an invalid URL: %v", err)
	}
	if u.Host != "127.0.0.1:9000" || u.EscapedPath() != "/bucket/dir/a%20b.txt" {
		t.Fatalf("unexpected URL: %s", raw)
	}
	q := u.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("algorithm = %q", q.Get("X-Amz-Algorithm"))
	}
	if q.Get("X-Amz-Expires") != "600" {
		t.Fatalf("expires = %q", q.Get("X-Amz-Expires"))
	}
	if !strings.HasPrefix(q.Get("X-Amz-Credential"), "AKID/") {
		t.Fatalf("credential = %q", q.Get("X-Amz-Credential"))
	}
	if q.Get("X-Amz-SignedHeaders") != "host" {
		t.Fatalf("signedHeaders = %q", q.Get("X-Amz-SignedHeaders"))
	}
	sig, err := hex.DecodeString(q.Get("X-Amz-Signature"))
	if err != nil || len(sig) != 32 {
		t.Fatalf("signature = %q, want 32-byte hex", q.Get("X-Amz-Signature"))
	}
}

func TestPresignURLClampsExpiry(t *testing.T) {
	s := &s3FileStorage{
		base:      &url.URL{Scheme: "http", Host: "127.0.0.1:9000"},
		accessKey: "AK",
		secretKey: "SK",
		bucket:    "bucket",
	}
	raw, err := s.PresignURL(context.Background(), "k", 10*24*time.Hour)
	if err != nil {
		t.Fatalf("PresignURL failed: %v", err)
	}
	u, _ := url.Parse(raw)
	if u.Query().Get("X-Amz-Expires") != "604800" {
		t.Fatalf("expires = %q, want clamped 604800", u.Query().Get("X-Amz-Expires"))
	}
	if _, err := s.PresignURL(context.Background(), "k", 0); err == nil {
		t.Fatal("non-positive expiry must be rejected")
	}
}

func TestSHA256HexEmpty(t *testing.T) {
	if got := sha256Hex(""); got != emptyPayloadHash {
		t.Fatalf("sha256Hex(\"\") = %q", got)
	}
}
