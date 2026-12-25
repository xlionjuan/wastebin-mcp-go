package wastebin //nolint:testpackage // white-box tests need access to unexported functions

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestCheckContentSize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		maxSize int64
		wantErr string
	}{
		{
			name:    "empty content within limit",
			content: "",
			maxSize: 100,
			wantErr: "",
		},
		{
			name:    "content exactly at limit",
			content: strings.Repeat("a", 100),
			maxSize: 100,
			wantErr: "",
		},
		{
			name:    "content within limit",
			content: "hello",
			maxSize: 100,
			wantErr: "",
		},
		{
			name:    "content exceeds limit",
			content: "this is too long",
			maxSize: 5,
			wantErr: "content exceeds the maximum allowed size",
		},
		{
			name:    "zero max size rejects all",
			content: "a",
			maxSize: 0,
			wantErr: "content exceeds the maximum allowed size",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkContentSize(tt.content, tt.maxSize)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
			} else {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("expected error containing %q, got %q", tt.wantErr, err.Error())
				}
			}
		})
	}
}

func TestParseExpires(t *testing.T) {
	t.Parallel()

	validExp := func(s string, defaultExp int) int {
		t.Helper()

		n, err := parseExpires(&s, defaultExp)
		if err != nil {
			t.Fatalf("parseExpires(%q, %d): unexpected error: %v", s, defaultExp, err)
		}

		return n
	}

	t.Run("nil falls back to default", func(t *testing.T) {
		t.Parallel()

		n, err := parseExpires(nil, 3600)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if n != 3600 {
			t.Errorf("expected 3600, got %d", n)
		}
	})

	t.Run("empty string falls back to default", func(t *testing.T) {
		t.Parallel()

		n, err := parseExpires(new(string), 7200)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if n != 7200 {
			t.Errorf("expected 7200, got %d", n)
		}
	})

	t.Run("bare number treated as seconds", func(t *testing.T) {
		t.Parallel()

		if n := validExp("3600", 0); n != 3600 {
			t.Errorf("expected 3600, got %d", n)
		}
	})

	t.Run("number with unit", func(t *testing.T) {
		t.Parallel()

		if n := validExp("1h", 0); n != 3600 {
			t.Errorf("expected 3600, got %d", n)
		}
	})

	t.Run("days unit", func(t *testing.T) {
		t.Parallel()

		if n := validExp("7d", 0); n != 604800 {
			t.Errorf("expected 604800, got %d", n)
		}
	})

	t.Run("weeks unit", func(t *testing.T) {
		t.Parallel()

		if n := validExp("2w", 0); n != 1209600 {
			t.Errorf("expected 1209600, got %d", n)
		}
	})

	t.Run("zero is valid", func(t *testing.T) {
		t.Parallel()

		n, err := parseExpires(nil, 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if n != 0 {
			t.Errorf("expected 0, got %d", n)
		}
	})

	t.Run("maximum allowed value", func(t *testing.T) {
		t.Parallel()

		if n := validExp("10y", 0); n != maxExpirationSeconds {
			t.Errorf("expected %d, got %d", maxExpirationSeconds, n)
		}
	})

	t.Run("negative number rejected", func(t *testing.T) {
		t.Parallel()

		v := "-1"

		_, err := parseExpires(&v, 0)
		if err == nil {
			t.Fatal("expected error for negative expiration, got nil")
		}

		if !strings.Contains(err.Error(), "expiration cannot be negative") {
			t.Errorf("expected 'expiration cannot be negative' in error, got %q", err.Error())
		}
	})

	t.Run("unknown unit rejected", func(t *testing.T) {
		t.Parallel()

		v := "5x"

		_, err := parseExpires(&v, 0)
		if err == nil {
			t.Fatal("expected error for unknown unit, got nil")
		}

		if !strings.Contains(err.Error(), "unknown expiration unit") {
			t.Errorf("expected 'unknown expiration unit' in error, got %q", err.Error())
		}
	})

	t.Run("value too large rejected", func(t *testing.T) {
		t.Parallel()

		v := "200y"

		_, err := parseExpires(&v, 0)
		if err == nil {
			t.Fatal("expected error for too-large expiration, got nil")
		}

		if !strings.Contains(err.Error(), "expiration exceeds maximum supported value") {
			t.Errorf("expected 'expiration exceeds maximum supported value' in error, got %q", err.Error())
		}

		if !strings.Contains(err.Error(), "exceeds maximum") {
			t.Errorf("expected 'exceeds maximum' in error, got %q", err.Error())
		}
	})
}

func TestParseExpires_WithDefault(t *testing.T) {
	t.Parallel()

	// Custom default should be validated too.
	tooLarge := 999999999

	_, err := parseExpires(nil, tooLarge)
	if err == nil {
		t.Fatal("expected error for too-large default, got nil")
	}

	if !strings.Contains(err.Error(), "expiration exceeds maximum supported value") {
		t.Errorf("expected 'expiration exceeds maximum supported value' in error, got %q", err.Error())
	}
}

type staticErrorTransport struct {
	err error
}

func (s *staticErrorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, s.err
}

func TestSendRequest_DNSError(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.ServerURL = "http://example.com"

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	h.httpClient.Transport = &staticErrorTransport{
		err: &net.DNSError{Err: "no such host", Name: "example.com"},
	}

	_, err = h.sendRequest(t.Context(), []byte(`{"text":"test"}`))
	if err == nil {
		t.Fatal("expected DNS error, got nil")
	}

	if !strings.Contains(err.Error(), "cannot resolve the server hostname") {
		t.Errorf("expected DNS resolution error, got: %v", err)
	}
}

func TestSendRequest_ConnectionRefused(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	_, err = h.sendRequest(t.Context(), []byte(`{"text":"test"}`))
	if err == nil {
		t.Fatal("expected connection error, got nil")
	}

	if !strings.Contains(err.Error(), "cannot connect to Wastebin server") {
		t.Errorf("expected connection error, got: %v", err)
	}
}

func TestNewWastebinClient_Valid(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.ServerURL = "http://localhost:8080"

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	if h.postURL != "http://localhost:8080/" {
		t.Errorf("expected postURL 'http://localhost:8080/', got %q", h.postURL)
	}
}

func TestSendRequest_TrailingData(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		// Valid JSON object followed by non-whitespace data.
		_, err := w.Write([]byte(`{"path":"/ABC123"}extra`))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	_, err = h.sendRequest(t.Context(), []byte(`{"text":"test"}`))
	if err == nil {
		t.Fatal("expected error for trailing data")
	}

	if !strings.Contains(err.Error(), "unexpected content after JSON response") {
		t.Errorf("expected trailing data error, got: %v", err)
	}
}

// countingBody wraps an io.ReadCloser and counts bytes read through it.
type countingBody struct {
	io.ReadCloser

	n *int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	m, err := b.ReadCloser.Read(p)
	*b.n += int64(m)

	return m, err
}

// readCountingTransport wraps an http.RoundTripper and wraps response bodies
// with a countingBody to track total bytes read from the wire.
type readCountingTransport struct {
	inner     http.RoundTripper
	readBytes *int64
}

func (t *readCountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	resp.Body = &countingBody{ReadCloser: resp.Body, n: t.readBytes}

	return resp, nil
}

func TestSendRequest_OversizedResponse_HugePath(t *testing.T) {
	t.Parallel()

	var readBytes int64

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		longPath := "/" + strings.Repeat("A", 10000)

		err := json.NewEncoder(w).Encode(map[string]string{"path": longPath})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	h.httpClient.Transport = &readCountingTransport{
		inner:     http.DefaultTransport,
		readBytes: &readBytes,
	}

	_, err = h.sendRequest(t.Context(), []byte(`{"text":"test"}`))
	if err == nil {
		t.Fatal("expected error for oversized response")
	}

	if !errors.Is(err, errResponseTooLarge) {
		t.Errorf("expected errResponseTooLarge, got: %v", err)
	}

	if readBytes > maxResponseBodyLength+1 {
		t.Errorf("read %d bytes from wire; expected at most %d (maxResponseBodyLength+1)", readBytes, maxResponseBodyLength+1)
	}
}

func TestSendRequest_TrailingData_HugeTrailing(t *testing.T) {
	t.Parallel()

	var readBytes int64

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		// Small valid JSON object followed by huge non-whitespace trailing data.
		_, err := w.Write([]byte(`{"path":"/ABC123"}` + strings.Repeat("X", 100000)))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	h.httpClient.Transport = &readCountingTransport{
		inner:     http.DefaultTransport,
		readBytes: &readBytes,
	}

	_, err = h.sendRequest(t.Context(), []byte(`{"text":"test"}`))
	if err == nil {
		t.Fatal("expected error for oversized trailing data")
	}

	if !errors.Is(err, errResponseTooLarge) {
		t.Errorf("expected errResponseTooLarge, got: %v", err)
	}

	if readBytes > maxResponseBodyLength+1 {
		t.Errorf("read %d bytes from wire; expected at most %d (maxResponseBodyLength+1)", readBytes, maxResponseBodyLength+1)
	}
}

func TestBuildRequest_EmptyPasswordRejected(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.ServerURL = "https://bin.example.com"

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	emptyPass := ""
	args := &CreatePasteArgs{Password: &emptyPass}

	_, err = h.buildRequest(args, "secret", "go", 0)
	if err == nil {
		t.Fatal("expected error for empty password, got nil")
	}

	if !errors.Is(err, errPasswordEmpty) {
		t.Errorf("expected errPasswordEmpty, got: %v", err)
	}
}

func TestReadFileContent_NonRegularNoAllowedPaths(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	cfg := DefaultConfig()
	cfg.ServerURL = "http://localhost:12345"

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	t.Run("directory", func(t *testing.T) {
		t.Parallel()

		_, _, err := h.readFileContent(tmpDir, nil, nil)
		if err == nil {
			t.Fatal("expected error for non-regular path, got nil")
		}

		if !errors.Is(err, errFilePathCannotBeUsed) {
			t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
		}

		if count := strings.Count(err.Error(), errFilePathCannotBeUsed.Error()); count != 1 {
			t.Errorf("expected errFilePathCannotBeUsed message once, found %d in %q", count, err.Error())
		}
	})

	t.Run("fifo", func(t *testing.T) {
		t.Parallel()

		fifoPath := filepath.Join(tmpDir, "test.fifo")

		err := syscall.Mkfifo(fifoPath, 0o600)
		if err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}

		_, _, err = h.readFileContent(fifoPath, nil, nil)
		if err == nil {
			t.Fatal("expected error for FIFO path, got nil")
		}

		if !errors.Is(err, errFilePathCannotBeUsed) {
			t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
		}

		if count := strings.Count(err.Error(), errFilePathCannotBeUsed.Error()); count != 1 {
			t.Errorf("expected errFilePathCannotBeUsed message once, found %d in %q", count, err.Error())
		}
	})
}

func TestWrapFilePathCannotBeUsed(t *testing.T) {
	t.Parallel()

	t.Run("does not double-wrap errFilePathCannotBeUsed", func(t *testing.T) {
		t.Parallel()

		got := wrapFilePathCannotBeUsed(errFilePathCannotBeUsed)
		if !errors.Is(got, errFilePathCannotBeUsed) {
			t.Errorf("errors.Is(%v, errFilePathCannotBeUsed) = false, want true", got)
		}

		if count := strings.Count(got.Error(), errFilePathCannotBeUsed.Error()); count != 1 {
			t.Errorf("expected errFilePathCannotBeUsed message once, found %d in %q", count, got.Error())
		}
	})

	t.Run("wraps underlying OS error", func(t *testing.T) {
		t.Parallel()

		got := wrapFilePathCannotBeUsed(syscall.EACCES)
		if !errors.Is(got, errFilePathCannotBeUsed) {
			t.Errorf("errors.Is(%v, errFilePathCannotBeUsed) = false, want true", got)
		}

		if !errors.Is(got, syscall.EACCES) {
			t.Errorf("errors.Is(%v, syscall.EACCES) = false, want true", got)
		}

		want := errFilePathCannotBeUsed.Error() + ": " + syscall.EACCES.Error()
		if got.Error() != want {
			t.Errorf("wrapFilePathCannotBeUsed(EACCES) = %q, want %q", got.Error(), want)
		}
	})
}

func TestSendRequest_422BodyTruncated(t *testing.T) {
	t.Parallel()

	longBody := strings.Repeat("a", maxErrorBodyLength+50)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)

		_, err := w.Write([]byte(longBody))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	defer ts.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	_, err = h.sendRequest(t.Context(), []byte(`{"text":"test"}`))
	if err == nil {
		t.Fatal("expected HTTP 422 error, got nil")
	}

	if !errors.Is(err, errServerValidation) {
		t.Errorf("expected errServerValidation, got: %v", err)
	}

	wantBody := longBody[:maxErrorBodyLength] + "..."

	httpErr, ok := errors.AsType[*HTTPError](err)
	if !ok {
		t.Fatalf("expected *HTTPError, got %T: %v", err, err)
	}

	if httpErr.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("StatusCode = %d, want %d", httpErr.StatusCode, http.StatusUnprocessableEntity)
	}

	if httpErr.Body != wantBody {
		t.Errorf("HTTPError.Body = %q (len %d), want %q (len %d)", httpErr.Body, len(httpErr.Body), wantBody, len(wantBody))
	}

	wantMsg := errServerValidation.Error() + ": " + wantBody
	if err.Error() != wantMsg {
		t.Errorf("err.Error() = %q, want %q", err.Error(), wantMsg)
	}
}

func TestReadFileContent_InvalidExtensionRejected(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	filePath := filepath.Join(tmpDir, "test.txt")

	err := os.WriteFile(filePath, []byte("hello"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.ServerURL = "http://localhost:12345"
	cfg.AllowedPaths = []string{tmpDir}

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	badExt := "a/b"
	translate := false

	_, _, err = h.readFileContent(filePath, &translate, &badExt)
	if err == nil {
		t.Fatal("expected error for invalid extension, got nil")
	}

	if !errors.Is(err, errInvalidExtension) {
		t.Errorf("expected errInvalidExtension, got: %v", err)
	}
}

func TestTranslateRequestError_NonRedirect(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		err     error
		wantSub string
	}{
		{
			name:    "non-redirect url.Error",
			err:     &url.Error{Op: "Post", URL: "https://example.com/", Err: io.ErrUnexpectedEOF},
			wantSub: "unexpected EOF",
		},
		{
			name:    "plain transport error",
			err:     io.ErrUnexpectedEOF,
			wantSub: "unexpected EOF",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := translateRequestError(tt.err).Error()

			if !strings.Contains(got, "HTTP request failed; ask the user to check the server URL and the network connection") {
				t.Errorf("expected guidance wording, got: %v", got)
			}

			if !strings.Contains(got, tt.wantSub) {
				t.Errorf("expected wrapped detail %q in message, got: %v", tt.wantSub, got)
			}
		})
	}
}

// TestTranslateRequestError_Redirects pins the redirect contract: each
// CheckRedirect sentinel surfaces as "<problem>; <guidance>: <request URL>"
// with the request URL only in the final ": <value>" suffix — the old
// "HTTP request failed: Post <url>: " net/http prefix must be gone — and the
// legacy sentinel stays reachable through errors.Is.
func TestTranslateRequestError_Redirects(t *testing.T) {
	t.Parallel()

	const requestURL = "https://bin.example.com/upload"

	tests := []struct {
		name     string
		sentinel error
		want     string
	}{
		{
			name:     "too many redirects",
			sentinel: errTooManyRedirects,
			want:     "stopped after 10 redirects; ask the user to check the server URL for a redirect loop",
		},
		{
			name:     "redirect to different host",
			sentinel: errRedirectDifferentHost,
			want:     "redirect to different host blocked; ask the user to check the server URL and its redirects",
		},
		{
			name:     "redirect scheme downgrade",
			sentinel: errRedirectSchemeDowngrade,
			want:     "redirect scheme downgrade from https to http blocked; use an https server URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// net/http wraps CheckRedirect failures in a *url.Error that
			// prefixes the request URL ("Post <url>: ..."); this is the shape
			// sendRequest feeds into translateRequestError.
			got := translateRequestError(&url.Error{Op: "Post", URL: requestURL, Err: tt.sentinel})
			if got == nil {
				t.Fatal("translateRequestError returned nil")
			}

			wantFull := tt.want + ": " + requestURL
			if got.Error() != wantFull {
				t.Errorf("translateRequestError() = %q, want %q", got.Error(), wantFull)
			}

			if strings.Contains(got.Error(), "HTTP request failed") {
				t.Errorf("must not contain the generic 'HTTP request failed' prefix, got: %q", got.Error())
			}

			stalePrefix := "Post " + requestURL + ": "
			if strings.Contains(got.Error(), stalePrefix) {
				t.Errorf("must not contain the net/http 'Post <url>: ' prefix, got: %q", got.Error())
			}

			if n := strings.Count(got.Error(), requestURL); n != 1 {
				t.Errorf("request URL must appear exactly once, found %d in %q", n, got.Error())
			}

			if !strings.HasSuffix(got.Error(), ": "+requestURL) {
				t.Errorf("request URL must be the final ': <value>' suffix, got: %q", got.Error())
			}

			if !errors.Is(got, tt.sentinel) {
				t.Errorf("errors.Is(%v, %v) = false, want true", got, tt.sentinel)
			}
		})
	}
}

// errSimulatedReadFailure is returned by failingReadBody to deterministically
// exercise the "failed to read Wastebin response" branch of sendRequest.
var errSimulatedReadFailure = errors.New("simulated transport read failure")

// failingReadBody is an io.ReadCloser whose Read always fails and that records
// when Close is called.
type failingReadBody struct {
	err   error
	close func()
}

func (b *failingReadBody) Read([]byte) (int, error) {
	return 0, b.err
}

func (b *failingReadBody) Close() error {
	if b.close != nil {
		b.close()
	}

	return nil
}

// failingReadTransport returns a synthetic successful HTTP response whose body
// fails on Read, avoiding any real network I/O so the test is deterministic.
type failingReadTransport struct {
	body *failingReadBody
}

func (t *failingReadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       t.body,
		Request:    req,
	}, nil
}

// TestSendRequest_ReadBodyError exercises the reachable
// "failed to read Wastebin response; ..." branch: the server returns an OK
// response but the body Read fails mid-transfer. It pins the complete guidance
// message, preserves the underlying error through errors.Is, and verifies the
// response body is closed by sendRequest's deferred close.
func TestSendRequest_ReadBodyError(t *testing.T) {
	t.Parallel()

	var closed bool

	cfg := DefaultConfig()
	cfg.ServerURL = "http://wastebin.example.com"

	h, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	readErr := errSimulatedReadFailure

	h.httpClient.Transport = &failingReadTransport{
		body: &failingReadBody{err: readErr, close: func() { closed = true }},
	}

	_, err = h.sendRequest(t.Context(), []byte(`{"text":"test"}`))
	if err == nil {
		t.Fatal("expected read failure error, got nil")
	}

	want := "failed to read Wastebin response; ask the user to check the server " +
		"configuration: simulated transport read failure"
	if err.Error() != want {
		t.Errorf("sendRequest error = %q, want %q", err.Error(), want)
	}

	if !errors.Is(err, readErr) {
		t.Errorf("errors.Is(%v, %v) = false, want true", err, readErr)
	}

	if !closed {
		t.Error("response body was not closed after the read failure")
	}
}
