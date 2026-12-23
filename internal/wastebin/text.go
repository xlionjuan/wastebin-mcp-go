package wastebin

import (
	"bytes"
	"unicode/utf8"
)

const (
	sniffSize       = 8192
	binaryThreshold = 0.05 // max ratio of control chars to still consider text
)

// binarySignatures lists magic-byte prefixes for common binary formats.
// Only 4-byte ZIP signatures are matched (PK\x03\x04, PK\x05\x06, PK\x07\x08) —
// plain "PK" alone is not a binary signal because it appears in ordinary text
// (e.g. "PK is a common initialism...").
var binarySignatures = [][]byte{
	[]byte("%PDF"),         // PDF
	{0x89, 'P', 'N', 'G'},  // PNG
	{'P', 'K', 0x03, 0x04}, // ZIP local file header
	{'P', 'K', 0x05, 0x06}, // ZIP end of central directory
	{'P', 'K', 0x07, 0x08}, // ZIP data descriptor
	{0x1f, 0x8b},           // GZip
	{0x7f, 'E', 'L', 'F'},  // ELF
}

// hasBinarySignature checks whether data starts with a known binary format
// magic-byte signature.
func hasBinarySignature(data []byte) bool {
	for _, sig := range binarySignatures {
		if bytes.HasPrefix(data, sig) {
			return true
		}
	}

	return false
}

// IsLikelyText checks if content looks like text.
// Checks:
// 0. Magic-byte signatures for common binary formats (PDF, PNG, ZIP, GZip, ELF)
// 1. First 8KB has no null bytes
// 2. First 8KB control character ratio (excluding \n\r\t) < 5%
// 3. Complete data is valid UTF-8.
func IsLikelyText(data []byte) bool {
	if len(data) == 0 {
		return true
	}

	// Guard against binary formats that happen to pass UTF-8 validation
	// (e.g. minimal ASCII PDFs starting with %PDF).
	if hasBinarySignature(data) {
		return false
	}

	size := min(len(data), sniffSize)
	buf := data[:size]

	var ctrlCount int

	for _, b := range buf {
		if b == 0 {
			return false
		}

		if b <= 0x1F && b != '\n' && b != '\r' && b != '\t' {
			ctrlCount++
		}
	}

	if float64(ctrlCount)/float64(len(buf)) >= binaryThreshold {
		return false
	}

	return utf8.Valid(data)
}
