package wastebin //nolint:testpackage // white-box tests need access to unexported types/functions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func writeJSONPathResponse(t *testing.T, w http.ResponseWriter, path string) {
	t.Helper()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	err := json.NewEncoder(w).Encode(map[string]string{"path": path})
	if err != nil {
		t.Errorf("failed to encode response: %v", err)
	}
}

// newTestClient starts an httptest.Server (cleaned up via t.Cleanup), builds a
// DefaultConfig pointing at it, applies opts, and returns the WastebinClient.
// A nil handler fails the test if any unexpected HTTP request arrives.
func newTestClient(t *testing.T, handler http.HandlerFunc, opts ...func(*Config)) *WastebinClient {
	t.Helper()

	if handler == nil {
		handler = func(_ http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected HTTP %s request to %s", r.Method, r.URL.Path)
		}
	}

	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL

	for _, opt := range opts {
		opt(cfg)
	}

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("NewWastebinClient: %v", err)
	}

	return client
}

// createAllowedDir creates an "allowed" subdirectory inside t.TempDir().
func createAllowedDir(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "allowed")

	err := os.Mkdir(dir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	return dir
}

// writeTestFile writes data to filepath.Join(dir, name) and returns the path.
func writeTestFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()

	path := filepath.Join(dir, name)

	err := os.WriteFile(path, data, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

// decodeJSONRequest decodes a JSON request body into a map for assertions.
func decodeJSONRequest(t *testing.T, r *http.Request) map[string]any {
	t.Helper()

	var req map[string]any

	err := json.NewDecoder(r.Body).Decode(&req)
	if err != nil {
		t.Fatalf("failed to decode request: %v", err)
	}

	return req
}

func TestCreatePaste_Success(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}

		if r.URL.Path != "/" {
			t.Errorf("expected /, got %s", r.URL.Path)
		}

		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected Content-Type application/json, got %s", ct)
		}

		req := decodeJSONRequest(t, r)

		if req["text"] != "hello world" {
			t.Errorf("expected text 'hello world', got %v", req["text"])
		}

		if req["extension"] != "go" {
			t.Errorf("expected extension 'go', got %v", req["extension"])
		}

		writeJSONPathResponse(t, w, "/ABC123.go")
	})

	content := "hello world"
	ext := "go"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content:   &content,
		Extension: &ext,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "ABC123" {
		t.Errorf("expected ID 'ABC123', got %q", resp.ID)
	}

	if resp.Hostname != client.baseURL.String() {
		t.Errorf("expected hostname %q, got %q", client.baseURL.String(), resp.Hostname)
	}

	if resp.URL != "/ABC123.go" {
		t.Errorf("expected URL '/ABC123.go', got %q", resp.URL)
	}

	if resp.Raw != "/raw/ABC123.go" {
		t.Errorf("expected Raw '/raw/ABC123.go', got %q", resp.Raw)
	}

	if resp.MarkdownRendered != "" {
		t.Errorf("expected empty MarkdownRendered, got %q", resp.MarkdownRendered)
	}

	if resp.Hint != "" {
		t.Errorf("expected empty Hint, got %q", resp.Hint)
	}
}

func TestCreatePaste_ExpirationParsed(t *testing.T) {
	t.Parallel()

	var capturedExt, capturedExpires any

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		capturedExt = req["extension"]
		capturedExpires = req["expires"]

		writeJSONPathResponse(t, w, "/EXP123")
	})

	content := "test"
	expires := "1h"
	ext := "go"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content:   &content,
		Expires:   &expires,
		Extension: &ext,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "EXP123" {
		t.Errorf("expected ID EXP123, got %q", resp.ID)
	}

	if capturedExpires != float64(3600) {
		t.Errorf("expected expires=3600, got %v", capturedExpires)
	}

	if capturedExt != "go" {
		t.Errorf("expected extension 'go', got %v", capturedExt)
	}
}

func TestCreatePaste_HTTPErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		statusCode int
		body       []byte
		wantErr    error
		wantSub    string
		forbidSub  string
	}{
		{
			name:       "403 forbidden",
			statusCode: http.StatusForbidden,
			body:       []byte("forbidden"),
			wantSub:    "server rejected the request",
		},
		{
			name:       "413 payload too large",
			statusCode: http.StatusRequestEntityTooLarge,
			body:       []byte("too large"),
			wantSub:    "content exceeds the server's maximum allowed size",
		},
		{
			name:       "422 unprocessable with body",
			statusCode: http.StatusUnprocessableEntity,
			body:       []byte("expiration value is invalid"),
			wantErr:    errServerValidation,
			wantSub:    "expiration value is invalid",
		},
		{
			name:       "422 unprocessable empty body",
			statusCode: http.StatusUnprocessableEntity,
			wantErr:    errServerValidation,
		},
		{
			name:       "500 unknown error hides body",
			statusCode: http.StatusInternalServerError,
			body:       []byte("internal error"),
			wantSub:    "unknown HTTP error; ask the user to check the server status or the request: HTTP 500",
			forbidSub:  "internal error",
		},
		{
			name:       "500 large body bounded",
			statusCode: http.StatusInternalServerError,
			body:       bytes.Repeat([]byte("A"), 1024*1024),
			wantSub:    "unknown HTTP error; ask the user to check the server status or the request: HTTP 500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.statusCode)

				if len(tt.body) > 0 {
					_, _ = w.Write(tt.body) //nolint:errcheck // Test helper write error is acceptable
				}
			})

			content := "test"

			_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
			if err == nil {
				t.Fatal("expected error, got nil")
			}

			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("expected error %v, got: %v", tt.wantErr, err)
			}

			if tt.wantSub != "" && !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("expected error containing %q, got: %v", tt.wantSub, err)
			}

			if tt.forbidSub != "" && strings.Contains(err.Error(), tt.forbidSub) {
				t.Errorf("expected error NOT to contain %q, got: %v", tt.forbidSub, err)
			}
		})
	}
}

func TestCreatePaste_ExpirationTooLarge(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, nil)

	content := "test"
	expires := "200y"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content: &content,
		Expires: &expires,
	})
	if err == nil {
		t.Fatal("expected error for too-large expiration, got nil")
	}

	if !strings.Contains(err.Error(), "expiration exceeds maximum supported value") {
		t.Errorf("expected expiration exceeds maximum error, got: %v", err)
	}
}

func TestCreatePaste_ExpirationMax(t *testing.T) {
	t.Parallel()

	var capturedExpires any

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		capturedExpires = req["expires"]

		writeJSONPathResponse(t, w, "/MAXEXP")
	})

	content := "test"
	expires := "10y"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content: &content,
		Expires: &expires,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "MAXEXP" {
		t.Errorf("expected ID MAXEXP, got %q", resp.ID)
	}

	if capturedExpires != float64(maxExpirationSeconds) {
		t.Errorf("expected expires=%f, got %v", float64(maxExpirationSeconds), capturedExpires)
	}
}

func TestCreatePaste_ContentTooLarge(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.MaxContentSize = 10
	})

	content := "this content is way longer than ten bytes"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	if !strings.Contains(err.Error(), "content exceeds the maximum allowed size") {
		t.Errorf("expected content too large error, got: %v", err)
	}
}

func TestCreatePaste_InputValidationErrors(t *testing.T) {
	t.Parallel()

	content := "test content"
	empty := ""
	filePath := "/tmp/test.txt"

	tests := []struct {
		name            string
		args            *CreatePasteArgs
		fileReadEnabled bool
		wantErr         error
	}{
		{
			name:            "both content and file_path",
			args:            &CreatePasteArgs{Content: &content, FilePath: &filePath},
			fileReadEnabled: true,
			wantErr:         errBothContentAndFilePath,
		},
		{
			name:            "neither content nor file_path",
			args:            &CreatePasteArgs{},
			fileReadEnabled: true,
			wantErr:         errNeitherContentNorFilePath,
		},
		{
			name:            "empty content",
			args:            &CreatePasteArgs{Content: &empty},
			fileReadEnabled: true,
			wantErr:         errContentEmpty,
		},
		{
			name:            "file read disabled rejects file_path",
			args:            &CreatePasteArgs{FilePath: &filePath},
			fileReadEnabled: false,
			wantErr:         errFileReadDisabled,
		},
		{
			name:            "mutual exclusivity beats file read disabled",
			args:            &CreatePasteArgs{Content: &content, FilePath: &filePath},
			fileReadEnabled: false,
			wantErr:         errBothContentAndFilePath,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := newTestClient(t, nil, func(cfg *Config) {
				cfg.FileReadEnabled = tt.fileReadEnabled
			})

			_, err := client.CreatePaste(t.Context(), tt.args)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("expected %v, got: %v", tt.wantErr, err)
			}
		})
	}
}

func TestCreatePaste_FileMode(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	fileContent := "hello from file"
	filePath := writeTestFile(t, allowedDir, "testfile.txt", []byte(fileContent))

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if req["text"] != fileContent {
			t.Errorf("expected text %q, got %v", fileContent, req["text"])
		}

		if req["extension"] != "txt" {
			t.Errorf("expected extension 'txt', got %v", req["extension"])
		}

		writeJSONPathResponse(t, w, "/XYZ789.txt")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "XYZ789" {
		t.Errorf("expected ID 'XYZ789', got %q", resp.ID)
	}

	if resp.URL != "/XYZ789.txt" {
		t.Errorf("expected URL '/XYZ789.txt', got %q", resp.URL)
	}

	if resp.Raw != "/raw/XYZ789.txt" {
		t.Errorf("expected Raw '/raw/XYZ789.txt', got %q", resp.Raw)
	}
}

func TestCreatePaste_FileMode_ExtensionOverride(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "script.py", []byte("print('hello')"))

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if req["extension"] != "go" {
			t.Errorf("expected extension 'go', got %v", req["extension"])
		}

		writeJSONPathResponse(t, w, "/ABC.go")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	ext := "go"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		FilePath:  &filePath,
		Extension: &ext,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCreatePaste_MarkdownRendered(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		ext          string
		wantReqExt   string
		responsePath string
		wantMD       string
		wantURL      string
	}{
		{
			name:         "md extension",
			ext:          "md",
			wantReqExt:   "md",
			responsePath: "/MARKDOWN.md",
			wantMD:       "/md/MARKDOWN.md",
			wantURL:      "/MARKDOWN.md",
		},
		{
			name:         "markdown extension",
			ext:          "markdown",
			wantReqExt:   "markdown",
			responsePath: "/POST.markdown",
			wantMD:       "/md/POST.markdown",
			wantURL:      "/POST.markdown",
		},
		{
			name:         "dot md normalized",
			ext:          ".md",
			wantReqExt:   "md",
			responsePath: "/DOTMD.md",
			wantMD:       "/md/DOTMD.md",
			wantURL:      "/DOTMD.md",
		},
		{
			name:         "uppercase MD normalized",
			ext:          "MD",
			wantReqExt:   "md",
			responsePath: "/UCMD.md",
			wantMD:       "/md/UCMD.md",
			wantURL:      "/UCMD.md",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				req := decodeJSONRequest(t, r)

				if req["extension"] != tt.wantReqExt {
					t.Errorf("expected extension %q, got %v", tt.wantReqExt, req["extension"])
				}

				writeJSONPathResponse(t, w, tt.responsePath)
			})

			content := "# Hello"

			resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
				Content:   &content,
				Extension: &tt.ext,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if resp.MarkdownRendered != tt.wantMD {
				t.Errorf("expected MarkdownRendered %q, got %q", tt.wantMD, resp.MarkdownRendered)
			}

			if resp.URL != tt.wantURL {
				t.Errorf("expected URL %q, got %q", tt.wantURL, resp.URL)
			}

			if resp.Hint != "" {
				t.Errorf("expected empty Hint, got %q", resp.Hint)
			}
		})
	}
}

func TestCreatePaste_Hint(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONPathResponse(t, w, "/NOPATH")
	})

	content := "no extension paste"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(resp.Hint, "Extension not detected") {
		t.Errorf("expected hint about extension, got %q", resp.Hint)
	}

	if resp.MarkdownRendered != "" {
		t.Errorf("expected empty MarkdownRendered, got %q", resp.MarkdownRendered)
	}
}

func TestCreatePaste_FileMode_BinaryFileRejected(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "binary.bin", []byte{0x00, 0xFF, 0xFE})

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if !errors.Is(err, errFileNotText) {
		t.Errorf("expected errFileNotText, got: %v", err)
	}
}

func TestCreatePaste_FileMode_StatError(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	nonExistentPath := filepath.Join(allowedDir, "nonexistent.txt")

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &nonExistentPath})
	if !errors.Is(err, errFilePathCannotBeUsed) {
		t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
	}
}

func TestCreatePaste_FileMode_FileTooLarge(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "large.txt", make([]byte, 100))

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
		cfg.MaxContentSize = 50
	})

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if err == nil {
		t.Fatal("expected error for oversized file")
	}

	if !strings.Contains(err.Error(), "content exceeds the maximum allowed size") {
		t.Errorf("expected content too large error, got: %v", err)
	}
}

func TestCreatePaste_FileMode_ReadError(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &allowedDir})
	if !errors.Is(err, errFilePathCannotBeUsed) {
		t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
	}
}

func TestCreatePaste_FileMode_PathNotAllowed(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	otherDir := filepath.Join(tmpDir, "other")

	for _, dir := range []string{allowedDir, otherDir} {
		err := os.Mkdir(dir, 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	filePath := writeTestFile(t, otherDir, "test.txt", []byte("hello"))

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if !errors.Is(err, errPathNotAllowed) {
		t.Errorf("expected errPathNotAllowed, got: %v", err)
	}
}

func TestCreatePaste_FileMode_SandboxTranslation(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	subDir := filepath.Join(allowedDir, "sub")

	err := os.Mkdir(subDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, subDir, "host_file.txt", []byte("translated content"))

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if req["text"] != "translated content" {
			t.Errorf("expected text 'translated content', got %v", req["text"])
		}

		writeJSONPathResponse(t, w, "/TRANSLATED.txt")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
		cfg.SandboxMounts = []SandboxMount{{HostPath: allowedDir, SandboxPath: "/workspace"}}
	})

	sandboxPath := "/workspace/sub/host_file.txt"
	translate := true

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		FilePath:             &sandboxPath,
		TranslateSandboxPath: &translate,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "TRANSLATED" {
		t.Errorf("expected ID 'TRANSLATED', got %q", resp.ID)
	}
}

func TestCreatePaste_FileMode_SandboxTranslationBlockedPath(t *testing.T) {
	t.Parallel()

	blockedDir := filepath.Join(t.TempDir(), "secret")

	err := os.Mkdir(blockedDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, blockedDir, "token.txt", []byte("blocked content"))

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.BlockedPaths = []blockedPathEntry{blockedEntry(blockedDir)}
		cfg.SandboxMounts = []SandboxMount{{HostPath: blockedDir, SandboxPath: "/workspace"}}
	})

	sandboxPath := "/workspace/token.txt"
	translate := true

	_, err = client.CreatePaste(t.Context(), &CreatePasteArgs{
		FilePath:             &sandboxPath,
		TranslateSandboxPath: &translate,
	})
	if !errors.Is(err, errUserBlockedPath) {
		t.Errorf("expected errUserBlockedPath, got: %v", err)
	}
}

func TestCreatePaste_FileMode_SandboxTranslation_Transparent(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	subDir := filepath.Join(allowedDir, "sub")

	err := os.Mkdir(subDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, subDir, "transparent_test.txt", []byte("transparent mode content"))

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if req["text"] != "transparent mode content" {
			t.Errorf("expected text 'transparent mode content', got %v", req["text"])
		}

		writeJSONPathResponse(t, w, "/TRANSPARENT.txt")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
		cfg.SandboxMounts = []SandboxMount{{HostPath: allowedDir, SandboxPath: "/workspace"}}
		cfg.SandboxTransparent = true
	})

	sandboxPath := "/workspace/sub/transparent_test.txt"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &sandboxPath})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "TRANSPARENT" {
		t.Errorf("expected ID 'TRANSPARENT', got %q", resp.ID)
	}
}

func TestCreatePaste_SandboxPathWithBlockedComponent_Rejected(t *testing.T) {
	t.Parallel()

	hostDir := filepath.Join(t.TempDir(), "realssh")

	err := os.Mkdir(hostDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, hostDir, "id_rsa", []byte("ssh-key-data"))

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{hostDir}
		cfg.SandboxMounts = []SandboxMount{{HostPath: hostDir, SandboxPath: "/container/home/.ssh"}}
	})

	sandboxPath := "/container/home/.ssh/id_rsa"
	translate := true

	_, err = client.CreatePaste(t.Context(), &CreatePasteArgs{
		FilePath:             &sandboxPath,
		TranslateSandboxPath: &translate,
	})
	if !errors.Is(err, errBuiltinBlockedComponent) {
		t.Errorf("expected errBuiltinBlockedComponent, got: %v", err)
	}
}

func TestCreatePaste_FileMode_SandboxTranslationWithoutFlag(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "direct.txt", []byte("direct content"))

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if req["text"] != "direct content" {
			t.Errorf("expected text 'direct content', got %v", req["text"])
		}

		writeJSONPathResponse(t, w, "/DIRECT.txt")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
		cfg.SandboxMounts = []SandboxMount{{HostPath: allowedDir, SandboxPath: "/workspace"}}
	})

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCreatePaste_FileMode_SandboxTranslationNoMounts(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, nil)

	sandboxPath := "/workspace/file.txt"
	translate := true

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		FilePath:             &sandboxPath,
		TranslateSandboxPath: &translate,
	})
	if !errors.Is(err, errSandboxTranslationNoMounts) {
		t.Errorf("expected errSandboxTranslationNoMounts, got: %v", err)
	}
}

func TestCreatePaste_FileMode_SandboxTranslationNoMatch(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.SandboxMounts = []SandboxMount{{HostPath: "/tmp", SandboxPath: "/workspace"}}
	})

	sandboxPath := "/other/path/file.txt"
	translate := true

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		FilePath:             &sandboxPath,
		TranslateSandboxPath: &translate,
	})
	if !errors.Is(err, errSandboxTranslationNoMatch) {
		t.Errorf("expected errSandboxTranslationNoMatch, got: %v", err)
	}
}

func TestCreatePaste_SandboxTranslationUnderMountHost_Rejected(t *testing.T) {
	t.Parallel()

	// HostPath "/" is valid after the filepath.Rel fix; it fails only because
	// the file does not exist on disk.
	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.SandboxMounts = []SandboxMount{{HostPath: "/", SandboxPath: "/workspace"}}
	})

	sandboxPath := "/workspace/foo"
	translate := true

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		FilePath:             &sandboxPath,
		TranslateSandboxPath: &translate,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	if errors.Is(err, errPathTraversal) {
		t.Errorf("expected non-traversal error after root-path fix, got errPathTraversal")
	}
}

func TestCreatePaste_SandboxPathTraversal_Rejected(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	allowedDir := filepath.Join(tmpDir, "allowed")
	outsideDir := filepath.Join(tmpDir, "outside")

	for _, dir := range []string{allowedDir, outsideDir} {
		err := os.Mkdir(dir, 0o750)
		if err != nil {
			t.Fatal(err)
		}
	}

	writeTestFile(t, outsideDir, "secret.txt", []byte("leaked"))

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
		cfg.SandboxMounts = []SandboxMount{{HostPath: allowedDir, SandboxPath: "/workspace"}}
	})

	tests := []struct {
		name string
		path string
	}{
		{"parent dir escape", "/workspace/../secret.txt"},
		{"double parent dir escape", "/workspace/../../etc/passwd"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			translate := true

			_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
				FilePath:             &tt.path,
				TranslateSandboxPath: &translate,
			})
			if !errors.Is(err, errPathTraversal) {
				t.Errorf("expected errPathTraversal, got: %v", err)
			}
		})
	}
}

func TestCreatePaste_SandboxPathWithoutTraversalFlag_StillBlocksTraversal(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	traversalPath := "../secret.txt"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &traversalPath})
	if !errors.Is(err, errPathTraversal) {
		t.Errorf("expected errPathTraversal, got: %v", err)
	}
}

func TestCreatePaste_ExtensionDetectionFromFilePath(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "script.py", []byte("print('hello')"))

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if req["extension"] != "py" {
			t.Errorf("expected extension 'py' from file path, got %v", req["extension"])
		}

		writeJSONPathResponse(t, w, "/SCRIPT.py")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "SCRIPT" {
		t.Errorf("expected ID 'SCRIPT', got %q", resp.ID)
	}
}

func TestCreatePaste_HintFromFileModeNoExtension(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "Dockerfile", []byte("FROM alpine"))

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if ext, ok := req["extension"]; ok {
			t.Errorf("expected extension to be omitted, got %v", ext)
		}

		writeJSONPathResponse(t, w, "/DOCKERFILE")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(resp.Hint, "Extension not detected") {
		t.Errorf("expected hint about extension, got %q", resp.Hint)
	}
}

func TestCreatePaste_ConnectionError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	server.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = server.URL

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	content := "test"

	_, err = client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	if !strings.Contains(err.Error(), "cannot connect to Wastebin server") {
		t.Errorf("expected connection error message, got: %v", err)
	}
}

func TestCreatePaste_MarkdownRenderedInFileMode(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "readme.md", []byte("# Readme"))

	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONPathResponse(t, w, "/README.md")
	}, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.MarkdownRendered != "/md/README.md" {
		t.Errorf("expected MarkdownRendered '/md/README.md', got %q", resp.MarkdownRendered)
	}
}

func TestNewWastebinClient_Invalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     *Config
		wantErr error
	}{
		{name: "nil config", cfg: nil, wantErr: errConfigRequired},
		{name: "empty server URL", cfg: &Config{}, wantErr: errServerURLRequired},
		{name: "bad URL", cfg: &Config{ServerURL: "://bad"}},
		{name: "no scheme", cfg: &Config{ServerURL: "localhost:8080"}, wantErr: errUnsupportedURLScheme},
		{name: "ftp scheme", cfg: &Config{ServerURL: "ftp://server"}, wantErr: errUnsupportedURLScheme},
		{name: "path without host", cfg: &Config{ServerURL: "http:///path"}, wantErr: errURLMissingHost},
		{name: "no host", cfg: &Config{ServerURL: "http://"}, wantErr: errURLMissingHost},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := NewWastebinClient(tt.cfg)
			if err == nil {
				t.Fatal("expected error, got nil")
			}

			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("expected %v, got: %v", tt.wantErr, err)
			}
		})
	}
}

func TestValidateServerURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		serverURL string
		wantErr   error
	}{
		{
			name:      "HTTP URL",
			serverURL: "http://bin.example.com",
		},
		{
			name:      "HTTPS URL",
			serverURL: "https://bin.example.com",
		},
		{
			name:      "base path",
			serverURL: "https://bin.example.com/wastebin/base/",
		},
		{
			name:      "username",
			serverURL: "https://user@bin.example.com",
			wantErr:   errURLUserInfo,
		},
		//nolint:gosec // This case intentionally verifies rejection of embedded credentials.
		{
			name:      "username and password",
			serverURL: "https://user:secret@bin.example.com/base",
			wantErr:   errURLUserInfo,
		},
		{
			name:      "query string",
			serverURL: "https://bin.example.com/base?tenant=a",
			wantErr:   errURLQuery,
		},
		{
			name:      "empty query",
			serverURL: "https://bin.example.com/base?",
			wantErr:   errURLQuery,
		},
		{
			name:      "fragment",
			serverURL: "https://bin.example.com/base#section",
			wantErr:   errURLFragment,
		},
		{
			name:      "escaped fragment",
			serverURL: "https://bin.example.com/base#section%2Fdetail",
			wantErr:   errURLFragment,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			baseURL, err := validateServerURL(&Config{ServerURL: tt.serverURL})
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("validateServerURL() error = %v, want %v", err, tt.wantErr)
				}

				if baseURL != nil {
					t.Errorf("validateServerURL() URL = %v, want nil", baseURL)
				}

				return
			}

			if err != nil {
				t.Fatalf("validateServerURL() unexpected error: %v", err)
			}

			if got := baseURL.String(); got != tt.serverURL {
				t.Errorf("validateServerURL() URL = %q, want %q", got, tt.serverURL)
			}
		})
	}
}

func TestBuildPasteResponse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		baseURL  string
		path     string
		ext      string
		wantHost string
		wantID   string
		wantURL  string
		wantRaw  string
		wantMD   string
		wantHint bool
	}{
		{
			name:     "with extension",
			baseURL:  "https://bin.example.com",
			path:     "/ABC.go",
			ext:      "go",
			wantHost: "https://bin.example.com",
			wantID:   "ABC",
			wantURL:  "/ABC.go",
			wantRaw:  "/raw/ABC.go",
		},
		{
			name:     "markdown extension",
			baseURL:  "https://bin.example.com",
			path:     "/POST.md",
			ext:      "md",
			wantHost: "https://bin.example.com",
			wantID:   "POST",
			wantURL:  "/POST.md",
			wantRaw:  "/raw/POST.md",
			wantMD:   "/md/POST.md",
		},
		{
			name:     "no extension sets hint",
			baseURL:  "https://bin.example.com",
			path:     "/NOPATH",
			ext:      "",
			wantHost: "https://bin.example.com",
			wantID:   "NOPATH",
			wantURL:  "/NOPATH",
			wantRaw:  "/raw/NOPATH",
			wantHint: true,
		},
		{
			name:     "multi-part extension",
			baseURL:  "https://bin.example.com",
			path:     "/abc.tar.gz",
			ext:      "tar.gz",
			wantHost: "https://bin.example.com",
			wantID:   "abc",
			wantURL:  "/abc.tar.gz",
			wantRaw:  "/raw/abc.tar.gz",
		},
		{
			name:     "trailing slash stripped from hostname",
			baseURL:  "https://bin.example.com/",
			path:     "/XYZ.go",
			ext:      "go",
			wantHost: "https://bin.example.com",
			wantID:   "XYZ",
			wantURL:  "/XYZ.go",
			wantRaw:  "/raw/XYZ.go",
		},
		{
			name:     "leading dot keeps full path as ID",
			baseURL:  "https://bin.example.com",
			path:     "/.hidden",
			ext:      "",
			wantHost: "https://bin.example.com",
			wantID:   ".hidden",
			wantURL:  "/.hidden",
			wantRaw:  "/raw/.hidden",
			wantHint: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			baseURL, _ := url.Parse(tt.baseURL) //nolint:errcheck // URL literal is safe
			resp := buildPasteResponse(baseURL, tt.path, tt.ext, false)

			if resp.Hostname != tt.wantHost {
				t.Errorf("Hostname = %q, want %q", resp.Hostname, tt.wantHost)
			}

			if resp.ID != tt.wantID {
				t.Errorf("ID = %q, want %q", resp.ID, tt.wantID)
			}

			if resp.URL != tt.wantURL {
				t.Errorf("URL = %q, want %q", resp.URL, tt.wantURL)
			}

			if resp.Raw != tt.wantRaw {
				t.Errorf("Raw = %q, want %q", resp.Raw, tt.wantRaw)
			}

			if resp.MarkdownRendered != tt.wantMD {
				t.Errorf("MarkdownRendered = %q, want %q", resp.MarkdownRendered, tt.wantMD)
			}

			if tt.wantHint && resp.Hint == "" {
				t.Error("expected non-empty Hint")
			}

			if !tt.wantHint && resp.Hint != "" {
				t.Errorf("expected empty Hint, got %q", resp.Hint)
			}
		})
	}
}

func TestValidateWastebinResponse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		path    string
		wantErr error
	}{
		{name: "empty path", path: "", wantErr: errInvalidWastebinResponse},
		{name: "just slash", path: "/", wantErr: errInvalidWastebinResponse},
		{name: "absolute URL", path: "https://evil.example.com/malicious", wantErr: errInvalidWastebinResponse},
		{name: "valid path with extension", path: "/ABC.go"},
		{name: "valid path only ID", path: "/abc123"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateWastebinResponse(wastebinResponse{Path: tt.path})
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("expected %v, got: %v", tt.wantErr, err)
				}

				return
			}

			if err != nil {
				t.Errorf("expected no error, got: %v", err)
			}
		})
	}
}

// errorReader is a helper for testing closeResponseBody with a body that
// returns an error on Close. It implements io.ReadCloser.
type errorReader struct{}

func (errorReader) Read(_ []byte) (int, error) { return 0, io.EOF }

func (errorReader) Close() error { return errors.New("close error") } //nolint:err113 // test helper

//nolint:paralleltest // intentional: modifies global slog state
func TestCloseResponseBody_CloseErrorLogged(t *testing.T) {
	// NOTE: no t.Parallel() — slog.SetDefault() modifies global state and
	// would race with other parallel tests that log via slog.Debug().

	// Create a slog handler that captures log records.
	var logBuf bytes.Buffer

	handler := slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})
	original := slog.Default()

	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(original)

	// Response body whose Close returns an error.
	resp := &http.Response{
		Body: &errorReader{},
	}

	closeResponseBody(resp)

	output := logBuf.String()
	if !strings.Contains(output, "failed to close response body") {
		t.Error("expected debug log about close error, got:", output)
	}
}

func TestIsConnectionError_NonMatch(t *testing.T) {
	t.Parallel()

	errTestNonDial := errors.New("some other error") //nolint:err113 // test helper error
	result := isConnectionError(errTestNonDial)

	if result {
		t.Error("expected false for non-dial error")
	}
}

func TestNewWastebinClient_RedirectFollowed(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect/" {
			http.Redirect(w, r, "/", http.StatusFound)

			return
		}

		writeJSONPathResponse(t, w, "/REDIRECTED")
	}))
	t.Cleanup(ts.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL + "/redirect"

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	content := "test"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "REDIRECTED" {
		t.Errorf("expected ID 'REDIRECTED', got %q", resp.ID)
	}
}

func TestNewWastebinClient_RedirectDifferentHostBlocked(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect/" {
			http.Redirect(w, r, "http://evil.example.com/malicious", http.StatusFound)

			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL + "/redirect"

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	content := "test"

	_, err = client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err == nil {
		t.Fatal("expected redirect error, got nil")
	}

	if !strings.Contains(err.Error(), "redirect to different host") {
		t.Errorf("expected redirect blocked error, got: %v", err)
	}
}

func TestNewWastebinClient_RedirectSchemeDowngradeBlocked(t *testing.T) {
	t.Parallel()

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect/" {
			//nolint:gosec // Test-only redirect to same host with scheme downgrade is intentional
			http.Redirect(w, r, "http://"+r.Host+"/", http.StatusFound)

			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = ts.URL + "/redirect"

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	client.httpClient.Transport = ts.Client().Transport

	content := "test"

	_, err = client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err == nil {
		t.Fatal("expected redirect scheme downgrade error, got nil")
	}

	if !strings.Contains(err.Error(), "redirect scheme downgrade") {
		t.Errorf("expected scheme downgrade error, got: %v", err)
	}
}

func TestNewWastebinClient_TooManyRedirects(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusFound)
	})

	content := "test"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err == nil {
		t.Fatal("expected too many redirects error, got nil")
	}

	if !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Errorf("expected stopped after 10 redirects error, got: %v", err)
	}
}

func TestShouldTranslateSandboxPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		mounts      []SandboxMount
		transparent bool
		requested   *bool
		want        bool
	}{
		{
			name:   "no mounts, nil requested, not transparent",
			mounts: nil,
			want:   false,
		},
		{
			name:        "no mounts, transparent true",
			mounts:      nil,
			transparent: true,
			want:        false,
		},
		{
			name:        "with mounts, transparent false, requested nil",
			mounts:      []SandboxMount{{HostPath: "/host", SandboxPath: "/sandbox"}},
			transparent: false,
			want:        false,
		},
		{
			name:        "with mounts, transparent false, requested false",
			mounts:      []SandboxMount{{HostPath: "/host", SandboxPath: "/sandbox"}},
			transparent: false,
			requested:   new(bool),
			want:        false,
		},
		{
			name:        "opt-in: with mounts, requested true",
			mounts:      []SandboxMount{{HostPath: "/host", SandboxPath: "/sandbox"}},
			transparent: false,
			requested: func() *bool {
				b := true

				return &b
			}(),
			want: true,
		},
		{
			name:        "transparent: with mounts, requested nil",
			mounts:      []SandboxMount{{HostPath: "/host", SandboxPath: "/sandbox"}},
			transparent: true,
			want:        true,
		},
		{
			name:        "transparent: with mounts, requested false (redundant but should still translate)",
			mounts:      []SandboxMount{{HostPath: "/host", SandboxPath: "/sandbox"}},
			transparent: true,
			requested:   new(bool),
			want:        true,
		},
		{
			name:        "transparent + explicit opt-in: with mounts, requested true",
			mounts:      []SandboxMount{{HostPath: "/host", SandboxPath: "/sandbox"}},
			transparent: true,
			requested: func() *bool {
				v := true

				return &v
			}(),
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{
				SandboxMounts:      tt.mounts,
				SandboxTransparent: tt.transparent,
			}

			got := shouldTranslateSandboxPath(cfg, tt.requested)
			if got != tt.want {
				t.Errorf("shouldTranslateSandboxPath() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCreatePaste_PasswordOverHTTP(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if _, ok := req["password"]; !ok {
			t.Error("expected password in request body")
		}

		writeJSONPathResponse(t, w, "/PASSWD")
	})

	content := "secret"
	password := "hunter2"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content:  &content,
		Password: &password,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.PasswordHint == "" {
		t.Error("expected PasswordHint to be set for password-protected paste")
	}

	if !strings.Contains(resp.PasswordHint, "Wastebin-Password") {
		t.Error("PasswordHint should mention Wastebin-Password header")
	}

	if strings.Contains(resp.PasswordHint, "?password=") {
		t.Error("PasswordHint must not recommend query-parameter password transport (URL secrets are logged)")
	}
}

func TestCreatePaste_PasswordOverHTTP_NonLoopbackRejected(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.ServerURL = "http://wastebin.example.com:8080"
	})

	content := "secret"
	password := "hunter2"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content:  &content,
		Password: &password,
	})
	if !errors.Is(err, errPasswordOverHTTP) {
		t.Errorf("expected errPasswordOverHTTP, got: %v", err)
	}
}

func TestCreatePaste_PasswordOverHTTP_NonLoopbackAllowedWithOverride(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := decodeJSONRequest(t, r)

		if _, ok := req["password"]; !ok {
			t.Error("expected password in request body")
		}

		writeJSONPathResponse(t, w, "/PASSWD")
	}))
	t.Cleanup(server.Close)

	cfg := DefaultConfig()
	cfg.ServerURL = "http://wastebin.example.com:12345"
	cfg.AllowInsecurePassword = true

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	serverBase, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("failed to parse server URL: %v", err)
	}

	client.httpClient.Transport = &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, serverBase.Host)
		},
	}

	content := "secret"
	password := "hunter2"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content:  &content,
		Password: &password,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.PasswordHint == "" {
		t.Error("expected PasswordHint to be set for password-protected paste")
	}
}

func TestIsLoopbackHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		host string
		want bool
	}{
		{name: "localhost", host: "localhost", want: true},
		{name: "localhost uppercase", host: "LOCALHOST", want: true},
		{name: "localhost mixed case", host: "LocalHost", want: true},
		{name: "localhost with port", host: "localhost:8080", want: true},
		{name: "IPv4 loopback", host: "127.0.0.1", want: true},
		{name: "IPv4 loopback with port", host: "127.0.0.1:8080", want: true},
		{name: "IPv6 loopback", host: "::1", want: true},
		{name: "IPv6 loopback bracketed", host: "[::1]", want: true},
		{name: "IPv6 loopback with port", host: "[::1]:8080", want: true},
		{name: "non-loopback hostname", host: "example.com", want: false},
		{name: "non-loopback hostname with port", host: "example.com:8080", want: false},
		{name: "non-loopback IPv4", host: "10.0.0.1", want: false},
		{name: "non-loopback IPv4 with port", host: "10.0.0.1:3000", want: false},
		{name: "empty string", host: "", want: false},
		{name: "IP without port IPv6", host: "::face", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := isLoopbackHost(tt.host)
			if got != tt.want {
				t.Errorf("isLoopbackHost(%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

func TestCreatePaste_InvalidExpiration(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, nil)

	content := "test"
	badExpiry := "not-a-valid-expiry"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content: &content,
		Expires: &badExpiry,
	})
	if err == nil {
		t.Fatal("expected error for invalid expiration")
	}

	if !strings.Contains(err.Error(), "invalid expiration format") {
		t.Errorf("expected 'invalid expiration format' error, got: %v", err)
	}
}

func TestCreatePaste_InvalidResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		wantErr error
		wantSub string
	}{
		{name: "malformed JSON", body: `{invalid json`, wantSub: "failed to parse Wastebin response"},
		{name: "missing path field", body: `{}`, wantErr: errInvalidWastebinResponse},
		{name: "empty path string", body: `{"path":""}`, wantErr: errInvalidWastebinResponse},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.body)) //nolint:errcheck // Test helper OK
			})

			content := "test"

			_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
			if err == nil {
				t.Fatal("expected error, got nil")
			}

			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("expected %v, got: %v", tt.wantErr, err)
			}

			if tt.wantSub != "" && !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("expected error containing %q, got: %v", tt.wantSub, err)
			}
		})
	}
}

func TestCreatePaste_RequestFields(t *testing.T) {
	t.Parallel()

	t.Run("title in body", func(t *testing.T) {
		t.Parallel()

		var capturedTitle any

		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			req := decodeJSONRequest(t, r)

			capturedTitle = req["title"]

			writeJSONPathResponse(t, w, "/TITLE")
		})

		content := "test"
		title := "My Test Paste"

		resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content, Title: &title})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if resp.ID != "TITLE" || capturedTitle != "My Test Paste" {
			t.Errorf("got ID=%q title=%v, want TITLE / 'My Test Paste'", resp.ID, capturedTitle)
		}
	})

	t.Run("burn_after_reading in body", func(t *testing.T) {
		t.Parallel()

		var capturedBurn any

		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			req := decodeJSONRequest(t, r)

			capturedBurn = req["burn_after_reading"]

			writeJSONPathResponse(t, w, "/BURN")
		})

		content := "test"
		burn := true

		resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content, BurnAfterReading: &burn})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if resp.ID != "BURN" || capturedBurn != true {
			t.Errorf("got ID=%q burn=%v, want BURN / true", resp.ID, capturedBurn)
		}
	})

	t.Run("default expires and omitted title", func(t *testing.T) {
		t.Parallel()

		var (
			capturedExpires any
			hasTitleKey     bool
		)

		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			req := decodeJSONRequest(t, r)

			capturedExpires = req["expires"]
			_, hasTitleKey = req["title"]

			writeJSONPathResponse(t, w, "/EXP")
		})

		content := "test"

		resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if resp.ID != "EXP" || capturedExpires != float64(31536000) {
			t.Errorf("got ID=%q expires=%v, want EXP / 31536000", resp.ID, capturedExpires)
		}

		if hasTitleKey {
			t.Error("expected title key to be omitted when Title is nil")
		}
	})
}

func TestCreatePaste_FileReadDisabled_AllowsContent(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONPathResponse(t, w, "/CONTENT")
	}, func(cfg *Config) {
		cfg.FileReadEnabled = false
	})

	content := "test content"

	resp, err := client.CreatePaste(t.Context(), &CreatePasteArgs{Content: &content})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ID != "CONTENT" {
		t.Errorf("expected ID CONTENT, got %q", resp.ID)
	}
}

func TestCreatePaste_FileMode_OpenError(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	filePath := writeTestFile(t, allowedDir, "noread.txt", []byte("content"))

	err := os.Chmod(filePath, 0o000)
	if err != nil {
		t.Fatal(err)
	}

	// Verify we aren't running as root (which ignores permissions).
	f, openErr := os.Open(filePath) //nolint:gosec // Test helper — intentional unreadable file
	if openErr == nil {
		_ = f.Close() //nolint:errcheck // Best-effort close before skip

		t.Skip("skipping: running as root — permission checks are bypassed")
	}

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	_, err = client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &filePath})
	if !errors.Is(err, errFilePathCannotBeUsed) {
		t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
	}
}

func TestCreatePaste_FileMode_NonRegularFileRejected(t *testing.T) {
	t.Parallel()

	allowedDir := createAllowedDir(t)
	fifoPath := filepath.Join(allowedDir, "nonregular.fifo")

	err := syscall.Mkfifo(fifoPath, 0o600)
	if err != nil {
		t.Skipf("skipping: cannot create FIFO: %v", err)
	}

	client := newTestClient(t, nil, func(cfg *Config) {
		cfg.AllowedPaths = []string{allowedDir}
	})

	_, err = client.CreatePaste(t.Context(), &CreatePasteArgs{FilePath: &fifoPath})
	if !errors.Is(err, errFilePathCannotBeUsed) {
		t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
	}
}

// TestCreatePaste_SymlinkSwapRace verifies that a post-validation symlink
// swap does not cause blocked-directory content to be uploaded.  An attacker
// goroutine rapidly flips the victim file between a regular file (with
// allowed content) and a symlink to a blocked-path file.  Under the old code
// (os.Open without O_NOFOLLOW) this would occasionally read blocked content;
// under the fix the fd-based openat+O_NOFOLLOW traversal only ever reads the
// original file or fails with an error — blocked content is never uploaded.
//
//nolint:paralleltest // Uses shared filesystem; goroutine coordination relies on global state
func TestCreatePaste_SymlinkSwapRace(t *testing.T) {
	tmpDir := t.TempDir()

	allowedDir := filepath.Join(tmpDir, "allowed")
	blockedDir := filepath.Join(tmpDir, "blocked")

	err := os.Mkdir(allowedDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Mkdir(blockedDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	// Write blocked content that must never reach the server.
	blockedContent := "BLOCKED-SECRET-DATA-" + t.Name()

	blockedFile := filepath.Join(blockedDir, "secret.txt")

	err = os.WriteFile(blockedFile, []byte(blockedContent), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// Allowed file content.
	realContent := "allowed-public-content-" + t.Name()

	victimFile := filepath.Join(allowedDir, "victim.txt")

	// Start with the real file.
	err = os.WriteFile(victimFile, []byte(realContent), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu              sync.Mutex
		blockedObserved bool
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any

		_ = json.NewDecoder(r.Body).Decode(&req) //nolint:errcheck // Test helper — best-effort decode

		if text, ok := req["text"].(string); ok {
			mu.Lock()
			if text == blockedContent {
				blockedObserved = true
			}
			mu.Unlock()
		}

		writeJSONPathResponse(t, w, "/RESULT.txt")
	}))
	defer server.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = server.URL
	cfg.AllowedPaths = []string{allowedDir}

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	// Attacker goroutine: rapidly flips the victim file between a regular
	// file and a symlink to the blocked file.  The rapid switching creates
	// a realistic TOCTOU window between validateFilePath and the open call.
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			// Replace with symlink.
			_ = os.Remove(victimFile)               //nolint:errcheck // Test helper — best-effort
			_ = os.Symlink(blockedFile, victimFile) //nolint:errcheck // Test helper — best-effort

			// Swap back to regular file.
			_ = os.Remove(victimFile)                                //nolint:errcheck // Test helper — best-effort
			_ = os.WriteFile(victimFile, []byte(realContent), 0o600) //nolint:errcheck // Test helper — best-effort
		}
	})

	// Run many CreatePaste attempts.  Statistically, some will hit the
	// window where validateFilePath sees the real file but open sees
	// the symlink.  With O_NOFOLLOW, those attempts simply fail — the
	// blocked content is never read.
	for range 200 {
		fp := victimFile

		_, _ = client.CreatePaste(ctx, &CreatePasteArgs{ //nolint:errcheck // Test helper — errors expected
			FilePath: &fp,
		})
	}

	cancel()
	wg.Wait()

	mu.Lock()
	if blockedObserved {
		t.Error("blocked content was uploaded — symlink swap protection failed")
	}
	mu.Unlock()
}

// TestCreatePaste_SymlinkSwapRace_NoAllowedPaths tests the case where
// ALLOWED_PATHS is empty and an intermediate directory (flipDir) is rapidly
// swapped between a real directory and a symlink to a blocked directory.  The
// openat+O_NOFOLLOW walk from / must reject the swapped intermediate component
// (ELOOP) rather than follow it to the blocked directory.
//
//nolint:paralleltest // Uses shared filesystem; goroutine coordination
func TestCreatePaste_SymlinkSwapRace_NoAllowedPaths(t *testing.T) {
	tmpDir := t.TempDir()

	flipDir := filepath.Join(tmpDir, "flip")
	blockedDir := filepath.Join(tmpDir, "blocked")

	err := os.MkdirAll(flipDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.MkdirAll(blockedDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	targetFile := "victim.txt"
	safeContent := "safe-data-" + t.Name()
	blockedContent := "BLOCKED-SECRET-" + t.Name()

	// Same filename in both directories — if the symlink is followed, the
	// blocked file with the same name would be opened.
	err = os.WriteFile(filepath.Join(flipDir, targetFile), []byte(safeContent), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(blockedDir, targetFile), []byte(blockedContent), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	victimPath := filepath.Join(flipDir, targetFile)

	var (
		mu              sync.Mutex
		blockedObserved bool
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any

		_ = json.NewDecoder(r.Body).Decode(&req) //nolint:errcheck // Test helper — best-effort decode

		if text, ok := req["text"].(string); ok {
			mu.Lock()
			if text == blockedContent {
				blockedObserved = true
			}
			mu.Unlock()
		}

		writeJSONPathResponse(t, w, "/RESULT.txt")
	}))
	defer server.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = server.URL
	cfg.BlockedPaths = []blockedPathEntry{blockedEntry(blockedDir)}
	// AllowedPaths is deliberately empty — exercises the no-ALLOWED_PATHS
	// branch of openFileResolved which walks from / with openat+O_NOFOLLOW.

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	// Attacker goroutine: rapidly flips flipDir between a real directory
	// (containing the safe victim.txt) and a symlink to blockedDir (which
	// also contains a victim.txt with blocked content).  A TOCTOU window
	// exists between validateFilePath (which calls EvalSymlinks) and the
	// openat+O_NOFOLLOW walk.
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			_ = os.RemoveAll(flipDir)           //nolint:errcheck // Test helper — best-effort
			_ = os.Symlink(blockedDir, flipDir) //nolint:errcheck // Test helper — best-effort
			_ = os.RemoveAll(flipDir)           //nolint:errcheck // Test helper — best-effort
			_ = os.MkdirAll(flipDir, 0o750)     //nolint:errcheck // Test helper — best-effort
			_ = os.WriteFile(                   //nolint:errcheck,nolintlint,gosec // Test helper
				filepath.Join(flipDir, targetFile),
				[]byte(safeContent), 0o600,
			)
		}
	})

	for range 200 {
		fp := victimPath

		_, _ = client.CreatePaste(ctx, &CreatePasteArgs{ //nolint:errcheck // Test helper — errors expected
			FilePath: &fp,
		})
	}

	cancel()
	wg.Wait()

	mu.Lock()
	if blockedObserved {
		t.Error("blocked content was uploaded — intermediate symlink swap protection failed")
	}
	mu.Unlock()
}

// TestCreatePaste_FileMode_PostReadSizeCheck_Race verifies that the
// post-read size check catches files that grow between f.Stat() and
// io.ReadAll.  A concurrent writer rapidly toggles the file between
// MaxContentSize bytes and 3×MaxContentSize bytes, so that some
// CreatePaste calls will see fi.Size() ≤ MaxContentSize (pre-check
// passes) but then actually read more (post-check catches).
//
//nolint:paralleltest // Shared filesystem; goroutine coordination
func TestCreatePaste_FileMode_PostReadSizeCheck_Race(t *testing.T) {
	tmpDir := t.TempDir()

	allowedDir := filepath.Join(tmpDir, "allowed")

	err := os.Mkdir(allowedDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	filePath := filepath.Join(allowedDir, "growing.txt")
	maxSize := int64(50)

	smallContent := make([]byte, maxSize)

	err = os.WriteFile(filePath, smallContent, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu                 sync.Mutex
		oversizeUploaded   bool
		errContentTooLarge bool
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any

		_ = json.NewDecoder(r.Body).Decode(&req) //nolint:errcheck // Test helper — best-effort decode

		if text, ok := req["text"].(string); ok {
			mu.Lock()
			if int64(len(text)) > maxSize {
				oversizeUploaded = true
			}
			mu.Unlock()
		}

		writeJSONPathResponse(t, w, "/RESULT.txt")
	}))
	defer server.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = server.URL
	cfg.AllowedPaths = []string{allowedDir}
	cfg.MaxContentSize = maxSize

	client, err := NewWastebinClient(cfg)
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())

	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	// Writer goroutine: rapidly toggle file size between small and large.
	largeContent := make([]byte, maxSize*3)

	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			_ = os.WriteFile(filePath, largeContent, 0o600) //nolint:errcheck // Test helper — best-effort
			_ = os.WriteFile(filePath, smallContent, 0o600) //nolint:errcheck // Test helper — best-effort
		}
	})

	for range 500 {
		fp := filePath

		_, err := client.CreatePaste(ctx, &CreatePasteArgs{
			FilePath: &fp,
		})
		if err != nil && strings.Contains(err.Error(), "content exceeds the maximum allowed size") {
			mu.Lock()
			errContentTooLarge = true
			mu.Unlock()
		}
	}

	cancel()
	wg.Wait()

	mu.Lock()
	if oversizeUploaded {
		t.Error("content exceeding MaxContentSize was uploaded — post-read size check race protection failed")
	}

	if !errContentTooLarge {
		t.Log("warning: race window not hit in 500 iterations; post-read size check not verified (non-deterministic)")
	}
	mu.Unlock()
}

// TestCreatePaste_FileMode_AllowedRootParentSymlinkSwap verifies that an
// ALLOWED_PATHS parent-directory symlink swap does NOT cause blocked content
// to be uploaded.  Unlike the race-based tests (which rely on timing), this
// test is deterministic: the symlink swap happens BEFORE openFileResolved is
// called.  findAllowedRoot performs string-based matching and still considers
// the path allowed, but the openat+O_NOFOLLOW walk from / rejects the
// symlinked intermediate component with ELOOP, causing openFileResolved to
// fail rather than follow the symlink to the blocked tree.
//
//nolint:paralleltest // Uses shared filesystem
func TestCreatePaste_FileMode_AllowedRootParentSymlinkSwap(t *testing.T) {
	tmpDir := t.TempDir()

	// Directory structure:
	//   real-parent/allowed/victim.txt        (safe — should be readable)
	//   blocked-parent/allowed/victim.txt     (should never be read)
	realParentDir := filepath.Join(tmpDir, "real-parent")
	blockedParentDir := filepath.Join(tmpDir, "blocked-parent")
	allowedDir := filepath.Join(realParentDir, "allowed")
	blockedAllowedDir := filepath.Join(blockedParentDir, "allowed")

	err := os.MkdirAll(allowedDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.MkdirAll(blockedAllowedDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	safeContent := "safe-content-" + t.Name()
	blockedContent := "BLOCKED-SECRET-" + t.Name()

	victimFile := filepath.Join(allowedDir, "victim.txt")
	blockedVictim := filepath.Join(blockedAllowedDir, "victim.txt")

	err = os.WriteFile(victimFile, []byte(safeContent), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(blockedVictim, []byte(blockedContent), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// The resolved path as computed by validateFilePath while real-parent is real.
	resolvedPath := victimFile

	// Now swap real-parent to a symlink to blocked-parent.
	// After this swap, resolvedPath is no longer reachable via the real
	// filesystem — instead, walking resolvedPath would end up at blockedVictim.
	err = os.RemoveAll(realParentDir)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink(blockedParentDir, realParentDir)
	if err != nil {
		t.Fatal(err)
	}

	// Call openFileResolved with allowedPaths set to the original allowed dir.
	// findAllowedRoot uses string matching and still accepts resolvedPath.
	// But the openat+O_NOFOLLOW walk from / will fail on the "real-parent"
	// component because it is now a symlink.  The test asserts an error.
	f, openErr := openFileResolved(resolvedPath, []string{allowedDir})
	if openErr == nil {
		_ = f.Close() //nolint:errcheck // Cleanup; not relevant to the assertion

		t.Fatal("expected error after parent-directory symlink swap, got nil")
	}

	// Also verify: if we bypass the regex test and try to open resolvedPath
	// directly through openFileResolved a second time, it should also fail
	// for the same reason (intermediate component is a symlink).
	f2, openErr2 := openFileResolved(resolvedPath, []string{allowedDir})
	if openErr2 == nil {
		_ = f2.Close() //nolint:errcheck // Cleanup

		t.Error("expected error even on second call — symlink should still be rejected")
	}
}

func TestNormalizeExtension(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "plain md", input: "md", want: "md"},
		{name: "dot md", input: ".md", want: "md"},
		{name: "double dot md", input: "..md", want: "md"},
		{name: "uppercase MD", input: "MD", want: "md"},
		{name: "mixed case", input: "MarkDown", want: "markdown"},
		{name: "dot uppercase", input: ".MD", want: "md"},
		{name: "with whitespace", input: "  md  ", want: "md"},
		{name: "dot markdown", input: ".markdown", want: "markdown"},
		{name: "go", input: "go", want: "go"},
		{name: "dot go", input: ".go", want: "go"},
		{name: "dots only", input: "...", want: ""},
		{name: "space only", input: "  ", want: ""},
		{name: "empty string", input: "", want: ""},
		{name: "path separator slash", input: "a/b", wantErr: true},
		{name: "path separator backslash", input: "a\\b", wantErr: true},
		{name: "query char", input: "md?refresh", wantErr: true},
		{name: "fragment char", input: "md#section", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := normalizeExtension(tt.input)

			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				if !errors.Is(err, errInvalidExtension) {
					t.Errorf("expected errInvalidExtension, got %v", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got != tt.want {
				t.Errorf("normalizeExtension(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestCreatePaste_InvalidExtension_Rejected(t *testing.T) {
	t.Parallel()

	client := newTestClient(t, nil)

	content := "test"
	badExt := "a/b"

	_, err := client.CreatePaste(t.Context(), &CreatePasteArgs{
		Content:   &content,
		Extension: &badExt,
	})
	if !errors.Is(err, errInvalidExtension) {
		t.Errorf("expected errInvalidExtension, got: %v", err)
	}
}
