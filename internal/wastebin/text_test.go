package wastebin //nolint:testpackage // white-box tests need access to unexported types/functions

import "testing"

func TestIsLikelyText_Empty(t *testing.T) {
	t.Parallel()

	if !IsLikelyText(nil) {
		t.Error("expected nil to be likely text")
	}

	if !IsLikelyText([]byte{}) {
		t.Error("expected empty slice to be likely text")
	}
}

func TestIsLikelyText_ValidUTF8(t *testing.T) {
	t.Parallel()

	data := []byte("Hello, 世界! This is a normal text file with valid UTF-8 content.\n")
	if !IsLikelyText(data) {
		t.Error("expected valid UTF-8 text to be likely text")
	}
}

func TestIsLikelyText_TruncatedMultiByte(t *testing.T) {
	t.Parallel()

	data := make([]byte, 8194)
	for i := range 8191 {
		data[i] = 'A'
	}

	data[8191] = 0xE4
	data[8192] = 0xB8
	data[8193] = 0xAD

	if !IsLikelyText(data) {
		t.Error("expected UTF-8 data split at the sniff boundary to be likely text")
	}
}

func TestIsLikelyText_InvalidUTF8(t *testing.T) {
	t.Parallel()
	// Invalid UTF-8 sequence: 0xFF is not valid UTF-8.
	data := []byte("Hello\xFFWorld")
	if IsLikelyText(data) {
		t.Error("expected invalid UTF-8 to not be likely text")
	}
}

func TestIsLikelyText_BinaryWithNulls(t *testing.T) {
	t.Parallel()
	// Binary data with null bytes.
	data := []byte{0x00, 0x01, 0x02, 0x48, 0x65, 0x6C}
	if IsLikelyText(data) {
		t.Error("expected data with null bytes to not be likely text")
	}
}

func TestIsLikelyText_HighControlCharRatio(t *testing.T) {
	t.Parallel()
	// More than 5% control characters (excluding \n\r	).
	// 10 control chars + 90 printable = 10%, above 5%.
	data := make([]byte, 100)
	for i := range 10 {
		data[i] = 0x01 // SOH control char
	}

	for i := 10; i < 100; i++ {
		data[i] = 'A'
	}

	if IsLikelyText(data) {
		t.Error("expected data with >5% control chars to not be likely text")
	}
}

func TestIsLikelyText_JustBelowThreshold(t *testing.T) {
	t.Parallel()
	// Control chars (excluding \n\r	) below 5%.
	// 3 control chars + 97 printable = ~3%, below 5%.
	data := make([]byte, 100)
	for i := range 3 {
		data[i] = 0x01 // SOH control char
	}

	for i := 3; i < 100; i++ {
		data[i] = 'A'
	}

	if !IsLikelyText(data) {
		t.Error("expected data with <5% control chars to be likely text")
	}
}

func TestIsLikelyText_NewlinesAndTabsAllowed(t *testing.T) {
	t.Parallel()
	// \n, \r, 	 should not count as control chars.
	data := []byte("line1\nline2\rline3\tline4\n")
	if !IsLikelyText(data) {
		t.Error("expected data with only \\n\\r\\t control chars to be likely text")
	}
}

func TestIsLikelyText_OnlyFirst8KB(t *testing.T) {
	t.Parallel()
	// Only first 8KB is checked; null bytes after that should pass.
	data := make([]byte, 16384)
	for i := range 8192 {
		data[i] = 'A'
	}
	// Null bytes after 8KB.
	for i := 8192; i < 16384; i++ {
		data[i] = 0x00
	}

	if !IsLikelyText(data) {
		t.Error("expected data with nulls only after 8KB to be likely text")
	}
}

// --- Magic-byte signature and edge-case tests ---

func TestIsLikelyText_BinarySignatures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data []byte
		want bool
	}{
		{
			name: "PDF magic bytes",
			data: []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n"),
			want: false,
		},
		{
			name: "PNG magic bytes",
			data: []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A},
			want: false,
		},
		{
			name: "ZIP local file magic bytes",
			data: []byte{'P', 'K', 0x03, 0x04, 'h', 'e', 'l', 'l', 'o'},
			want: false,
		},
		{
			name: "ZIP central dir magic bytes",
			data: []byte{'P', 'K', 0x05, 0x06, 'h', 'e', 'l', 'l', 'o'},
			want: false,
		},
		{
			name: "ZIP64 magic bytes",
			data: []byte{'P', 'K', 0x07, 0x08, 'h', 'e', 'l', 'l', 'o'},
			want: false,
		},
		{
			name: "GZip magic bytes",
			data: []byte{0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00},
			want: false,
		},
		{
			name: "ELF magic bytes",
			data: []byte{0x7f, 'E', 'L', 'F', 0x02, 0x01, 0x01, 0x00},
			want: false,
		},
		{
			name: "text starting with P",
			data: []byte("Parking instructions for the building"),
			want: true,
		},
		{
			name: "text starting with percent",
			data: []byte("% discount applied to all items"),
			want: true,
		},
		{
			name: "text starting with PK",
			data: []byte("PK is a common initialism in many contexts"),
			want: true,
		},
		{
			name: "short PK",
			data: []byte("PK"),
			want: true,
		},
		{
			name: "short percent",
			data: []byte("%"),
			want: true,
		},
		{
			name: "short P",
			data: []byte("P"),
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := IsLikelyText(tt.data); got != tt.want {
				t.Errorf("IsLikelyText(%q) = %v, want %v", tt.data, got, tt.want)
			}
		})
	}
}
