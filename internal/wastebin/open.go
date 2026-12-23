package wastebin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Sentinel errors are defined in errors.go.

// openFileResolved opens a file with symlink-safe semantics:
//   - When allowed paths are configured, uses openat(2) with O_NOFOLLOW from each
//     candidate root directory's pinned fd, so that a post-validation symlink swap
//     can only cause the open to fail (ELOOP) rather than follow a symlink to a
//     blocked path.
//   - When no allowed paths are configured, walks every path component from the
//     root directory / using openat(2) with O_NOFOLLOW, providing the same level
//     of protection against intermediate symlink swaps.
func openFileResolved(resolvedPath string, allowedPaths []string) (*os.File, error) {
	if len(allowedPaths) > 0 {
		return openFileFromRoot(resolvedPath, allowedPaths)
	}

	// Walk from / with openat+O_NOFOLLOW so that no component — intermediate
	// or final — can be a symlink.  This is equivalent to treating "/" as
	// the implicit allowed root.
	return openFileFromRoot(resolvedPath, []string{"/"})
}

// openFileFromRoot opens resolvedPath after verifying it is under one of the
// allowed roots.  Instead of opening the root path directly (which would be
// subject to a TOCTOU race if an intermediate parent directory is swapped to
// a symlink), it opens / with O_NOFOLLOW and walks every path component via
// openat(2) with O_NOFOLLOW.  This guarantees that no component — including
// the root path's parents — can be a symlink at open time.
func openFileFromRoot(resolvedPath string, allowedPaths []string) (*os.File, error) {
	if !isAllowedPath(resolvedPath, allowedPaths) {
		return nil, errPathNotAllowed
	}

	// Open / as the trusted starting point.  O_NOFOLLOW on "/" is defensive
	// (the root directory cannot be a symlink on Linux).
	root, err := os.OpenFile("/", os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck // Read-only directory; close error non-critical

	// Walk every component from / to the resolved path with openat+O_NOFOLLOW.
	// Any symlink swap causes openat to fail (ENOTDIR for intermediate
	// components with O_DIRECTORY on Linux, ELOOP for the final component)
	// instead of following.
	relFromRoot := strings.TrimPrefix(resolvedPath, "/")

	return openRelNoFollow(root, relFromRoot)
}

// openRelNoFollow walks every component of relPath from the directory fd dir
// using openat(2) with O_RDONLY|O_NOFOLLOW|O_CLOEXEC.  Intermediate components
// are opened with O_DIRECTORY so non-directories (including FIFOs) fail
// atomically with ENOTDIR without blocking; the final component is opened with
// O_NONBLOCK and verified to be a regular file before being returned as an
// *os.File.  On Linux, if an intermediate component is a symlink (or is
// replaced by one concurrently), openat with O_NOFOLLOW|O_DIRECTORY fails with
// ENOTDIR (mapped to errFilePathCannotBeUsed); if the final component is a
// symlink, it fails with ELOOP instead of following it.
func openRelNoFollow(dir *os.File, relPath string) (*os.File, error) {
	parts := splitPath(relPath)
	if len(parts) == 0 {
		return nil, errOpenEmptyPath
	}

	firstFd := int(dir.Fd())
	parentFd := firstFd

	defer func() {
		if parentFd != firstFd {
			_ = unix.Close(parentFd) //nolint:errcheck // Best-effort close on unwind
		}
	}()

	for i, part := range parts {
		isLast := i == len(parts)-1
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC

		if isLast {
			flags |= unix.O_NONBLOCK
		} else {
			flags |= unix.O_DIRECTORY
		}

		fd, err := unix.Openat(parentFd, part, flags, 0)
		if err != nil {
			if !isLast && errors.Is(err, unix.ENOTDIR) {
				return nil, errFilePathCannotBeUsed
			}

			return nil, err
		}

		if isLast {
			return validateRegularFile(fd, filepath.Join(dir.Name(), relPath))
		}

		if parentFd != firstFd {
			_ = unix.Close(parentFd) //nolint:errcheck // Parent fd closed after child opened
		}

		parentFd = fd
	}

	return nil, errOpenEmptyPath
}

// validateRegularFile verifies that the file descriptor fd points to a
// regular file.  If the fstat call itself fails the error is propagated as-is;
// if the file exists but is not a regular file (e.g. a FIFO or device node)
// errFilePathCannotBeUsed is returned.  On any failure fd is closed before
// returning.
func validateRegularFile(fd int, name string) (*os.File, error) {
	var stat unix.Stat_t

	fstatErr := unix.Fstat(fd, &stat)
	if fstatErr != nil {
		_ = unix.Close(fd) //nolint:errcheck // Close on stat failure

		return nil, fstatErr
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd) //nolint:errcheck // Close non-regular file

		return nil, errFilePathCannotBeUsed
	}

	return os.NewFile(uintptr(fd), name), nil
}

// splitPath splits a relative path into non-empty components.
func splitPath(relPath string) []string {
	cleaned := filepath.ToSlash(filepath.Clean(relPath))
	parts := strings.Split(cleaned, "/")

	var result []string

	for _, p := range parts {
		if p != "" && p != "." {
			result = append(result, p)
		}
	}

	return result
}
