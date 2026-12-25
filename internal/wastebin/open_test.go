package wastebin //nolint:testpackage // white-box tests need access to unexported functions

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestOpenRelNoFollow_EmptyPath(t *testing.T) {
	t.Parallel()

	parent, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	//nolint:errcheck // Read-only dir; close error non-critical
	defer parent.Close()

	_, err = openRelNoFollow(parent, "")
	if !errors.Is(err, errOpenEmptyPath) {
		t.Errorf("expected errOpenEmptyPath, got: %v", err)
	}

	_, err = openRelNoFollow(parent, ".")
	if !errors.Is(err, errOpenEmptyPath) {
		t.Errorf("expected errOpenEmptyPath for '.', got: %v", err)
	}
}

func TestOpenRelNoFollow_IntermediateNonDirectory(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	subDir := filepath.Join(tmpDir, "subdir")

	err := os.Mkdir(subDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	notADir := filepath.Join(subDir, "notadir")

	err = os.WriteFile(notADir, []byte("i am a file, not a directory"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// Two-level intermediate path: the first level "subdir" is a real
	// directory (opened from the root fd), the second level "notadir" is
	// a file (opened from subdir's fd, where parentFd != firstFd).
	// This exercises both the mode check AND the parentFd != firstFd
	// cleanup branch in the error path.
	//nolint:gosec // Test helper opens known temp dir
	parent, err := os.Open(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	//nolint:errcheck // Read-only dir; close error non-critical
	defer parent.Close()

	_, err = openRelNoFollow(parent, "subdir/notadir/somechild.txt")
	if err == nil {
		t.Fatal("expected error for intermediate non-directory component")
	}

	if !errors.Is(err, errFilePathCannotBeUsed) {
		t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
	}
}

func TestOpenFileResolved_NonexistentRootFails(t *testing.T) {
	t.Parallel()

	// Use a path that IS contained in the allowed root (so isAllowedPath
	// succeeds), but the root directory itself does not exist on disk (so
	// walking from "/" via openRelNoFollow fails).
	_, err := openFileResolved("/nonexistent-root/subdir/file", []string{"/nonexistent-root"})
	if err == nil {
		t.Fatal("expected error when root directory does not exist")
	}
}

func TestOpenFileResolved_PathNotUnderAllowedRoot(t *testing.T) {
	t.Parallel()

	// When isAllowedPath fails (path not under any allowed root),
	// openFileResolved returns errPathNotAllowed.
	_, err := openFileResolved("/some/other/path/file.txt", []string{"/tmp/allowed"})
	if !errors.Is(err, errPathNotAllowed) {
		t.Errorf("expected errPathNotAllowed, got: %v", err)
	}
}

func TestValidateRegularFile_RegularFile(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	filePath := filepath.Join(tmpDir, "regular.txt")

	err := os.WriteFile(filePath, []byte("content"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	fd, openErr := unix.Open(filePath, unix.O_RDONLY, 0)
	if openErr != nil {
		t.Fatal(openErr)
	}

	result, validateErr := validateRegularFile(fd, filePath)
	if validateErr != nil {
		t.Fatalf("expected no error, got: %v", validateErr)
	}

	closeErr := result.Close()
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

func TestValidateRegularFile_InvalidFd(t *testing.T) {
	t.Parallel()

	_, err := validateRegularFile(-1, "/nonexistent")
	if err == nil {
		t.Fatal("expected error for invalid fd")
	}
}

func TestValidateRegularFile_FIFO(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	fifoPath := filepath.Join(tmpDir, "test.fifo")

	mkfifoErr := unix.Mkfifo(fifoPath, 0o600)
	if mkfifoErr != nil {
		t.Fatal(mkfifoErr)
	}

	fd, openErr := unix.Open(fifoPath, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if openErr != nil {
		t.Fatal(openErr)
	}

	_, err := validateRegularFile(fd, fifoPath)
	if !errors.Is(err, errFilePathCannotBeUsed) {
		t.Errorf("expected errFilePathCannotBeUsed, got: %v", err)
	}
}

func TestOpenRelNoFollow_FIFORejected(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	fifoPath := filepath.Join(tmpDir, "test.fifo")

	mkfifoErr := unix.Mkfifo(fifoPath, 0o600)
	if mkfifoErr != nil {
		t.Fatal(mkfifoErr)
	}

	//nolint:gosec // Test helper opens known temp dir
	parent, err := os.Open(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	//nolint:errcheck // Read-only dir; close error non-critical
	defer parent.Close()

	// Use a goroutine with timeout to detect blocking: a FIFO opened
	// without O_NONBLOCK hangs forever on O_RDONLY when no writer exists.
	done := make(chan struct{})

	var openErr error

	go func() {
		_, openErr = openRelNoFollow(parent, "test.fifo")

		close(done)
	}()

	select {
	case <-done:
		if !errors.Is(openErr, errFilePathCannotBeUsed) {
			t.Errorf("expected errFilePathCannotBeUsed for FIFO, got: %v", openErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("openRelNoFollow blocked on FIFO (test timeout)")
	}
}

func TestOpenRelNoFollow_IntermediateFIFORejected(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()

	subDir := filepath.Join(tmpDir, "subdir")

	err := os.Mkdir(subDir, 0o750)
	if err != nil {
		t.Fatal(err)
	}

	fifoPath := filepath.Join(subDir, "fifo-dir")

	mkfifoErr := unix.Mkfifo(fifoPath, 0o600)
	if mkfifoErr != nil {
		t.Fatal(mkfifoErr)
	}

	//nolint:gosec // Test helper opens known temp dir
	parent, err := os.Open(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	//nolint:errcheck // Read-only dir; close error non-critical
	defer parent.Close()

	// Intermediate path component replaced with a FIFO must fail immediately
	// with ENOTDIR (mapped to errFilePathCannotBeUsed) rather than blocking.
	done := make(chan struct{})

	var openErr error

	go func() {
		_, openErr = openRelNoFollow(parent, "subdir/fifo-dir/child.txt")

		close(done)
	}()

	select {
	case <-done:
		if !errors.Is(openErr, errFilePathCannotBeUsed) {
			t.Errorf("expected errFilePathCannotBeUsed for intermediate FIFO, got: %v", openErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("openRelNoFollow blocked on intermediate FIFO (test timeout)")
	}
}
