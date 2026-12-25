package wastebin //nolint:testpackage // white-box tests need access to unexported types

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func parseToolSchema(t *testing.T, cfg *Config) (map[string]any, map[string]any) {
	t.Helper()

	schema, err := BuildToolSchema(cfg)
	if err != nil {
		t.Fatalf("BuildToolSchema failed: %v", err)
	}

	var parsed map[string]any

	err = json.Unmarshal(schema, &parsed)
	if err != nil {
		t.Fatalf("failed to unmarshal schema: %v", err)
	}

	props, ok := parsed["properties"].(map[string]any)
	if !ok {
		t.Fatal("expected 'properties' to be an object")
	}

	return parsed, props
}

func propDescription(t *testing.T, props map[string]any, name string) string {
	t.Helper()

	prop, ok := props[name].(map[string]any)
	if !ok {
		t.Fatalf("expected %q property to be a map, got %T", name, props[name])
	}

	desc, ok := prop["description"].(string)
	if !ok {
		t.Fatalf("expected %q description to be a string, got %T", name, prop["description"])
	}

	return desc
}

func TestSchemaBuilder_ContentRequired(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = false

	parsed, props := parseToolSchema(t, cfg)

	required, ok := parsed["required"].([]any)
	if !ok {
		t.Fatal("expected 'required' to be an array")
	}

	if !slices.Contains(required, any("content")) {
		t.Error("expected 'content' to be required when FileReadEnabled=false")
	}

	if _, exists := props["file_path"]; exists {
		t.Error("expected no 'file_path' when FileReadEnabled=false")
	}

	if _, exists := props["translate_sandbox_path"]; exists {
		t.Error("expected no 'translate_sandbox_path' when FileReadEnabled=false")
	}
}

func TestSchemaBuilder_FileModeEnabled(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = true

	parsed, props := parseToolSchema(t, cfg)

	if _, ok := parsed["required"]; ok {
		t.Error("expected no 'required' when FileReadEnabled=true (content is optional)")
	}

	if _, exists := props["file_path"]; !exists {
		t.Error("expected 'file_path' when FileReadEnabled=true")
	}

	if _, exists := props["translate_sandbox_path"]; exists {
		t.Error("expected no 'translate_sandbox_path' when no sandbox mounts")
	}
}

func TestSchemaBuilder_SandboxMounts(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = true
	cfg.SandboxMounts = []SandboxMount{
		{HostPath: "/host/data", SandboxPath: "/sandbox/data"},
	}
	cfg.SandboxTransparent = false

	_, props := parseToolSchema(t, cfg)

	if _, exists := props["translate_sandbox_path"]; !exists {
		t.Error("expected 'translate_sandbox_path' when mounts configured and not transparent")
	}
}

func TestSchemaBuilder_SandboxTransparent(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = true
	cfg.SandboxMounts = []SandboxMount{
		{HostPath: "/host/data", SandboxPath: "/sandbox/data"},
	}
	cfg.SandboxTransparent = true

	_, props := parseToolSchema(t, cfg)

	if _, exists := props["translate_sandbox_path"]; exists {
		t.Error("expected no 'translate_sandbox_path' when SandboxTransparent=true")
	}
}

func TestSchemaBuilder_AdditionalProperties(t *testing.T) {
	t.Parallel()

	parsed, _ := parseToolSchema(t, DefaultConfig())

	if addProps, ok := parsed["additionalProperties"]; !ok || addProps != false {
		t.Error("expected additionalProperties to be false")
	}
}

func TestSchemaBuilder_BasicFields(t *testing.T) {
	t.Parallel()

	_, props := parseToolSchema(t, DefaultConfig())

	expectedFields := []string{
		"content",
		"extension",
		"expires",
		"title",
		"burn_after_reading",
		"password",
	}

	for _, field := range expectedFields {
		if _, exists := props[field]; !exists {
			t.Errorf("expected property %q to exist", field)
		}
	}

	// Password must have minLength: 1.
	passwordMap, ok := props["password"].(map[string]any)
	if !ok {
		t.Fatalf("expected password to be a map, got %T", props["password"])
	}

	minLength, ok := passwordMap["minLength"]
	if !ok {
		t.Fatal("expected password to have minLength")
	}

	if minLength != float64(1) {
		t.Errorf("expected password minLength=1, got %v", minLength)
	}

	passwordDesc := propDescription(t, props, "password")

	if !strings.Contains(passwordDesc, "Wastebin-Password header") {
		t.Error("password description should mention Wastebin-Password header")
	}

	if strings.Contains(passwordDesc, "query parameter") {
		t.Error("password description must not recommend query-parameter password transport (URL secrets are logged)")
	}
}

func TestSchemaBuilder_BuildToolDescription(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	desc := BuildToolDescription(cfg)

	if !strings.Contains(desc, "content") {
		t.Error("expected description to mention content")
	}

	if !strings.Contains(desc, "file_path") {
		t.Error("expected description to mention file_path")
	}

	if !strings.Contains(desc, "hostname") {
		t.Error("expected description to mention hostname")
	}

	if !strings.Contains(desc, "raw") {
		t.Error("expected description to mention raw")
	}

	if !strings.Contains(desc, "markdown_rendered") {
		t.Error("expected description to mention markdown_rendered")
	}

	if !strings.Contains(desc, "Wastebin-Password header") {
		t.Error("tool description should mention Wastebin-Password header")
	}

	if strings.Contains(desc, "query parameter") {
		t.Error("tool description must not recommend query-parameter password transport (URL secrets are logged)")
	}
}

func TestSchemaBuilder_SchemaTypeObject(t *testing.T) {
	t.Parallel()

	parsed, _ := parseToolSchema(t, DefaultConfig())

	if typ, ok := parsed["type"]; !ok || typ != "object" {
		t.Errorf("expected type 'object', got %v", typ)
	}
}

func TestSchemaBuilder_ExpiresDescriptionIncludesDefault(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.DefaultExpires = 3600 // 1 hour

	_, props := parseToolSchema(t, cfg)
	desc := propDescription(t, props, "expires")

	if !strings.Contains(desc, "1 hour") {
		t.Errorf("expected expires description to mention '1 hour', got: %s", desc)
	}
}

func TestSchemaBuilder_ContentDescriptionWithFileMode(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = true

	_, props := parseToolSchema(t, cfg)
	desc := propDescription(t, props, "content")

	if !strings.Contains(desc, "file_path") {
		t.Error("expected content description to mention file_path when file mode is enabled")
	}
}

func TestSchemaBuilder_ContentDescriptionWithoutFileMode(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = false

	_, props := parseToolSchema(t, cfg)
	desc := propDescription(t, props, "content")

	if strings.Contains(desc, "file_path") {
		t.Error("expected content description to NOT mention file_path when file read is disabled")
	}
}

func TestSchemaBuilder_FilePathDescription_SandboxTranslationMentioned(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = true
	cfg.SandboxMounts = []SandboxMount{
		{HostPath: "/host/data", SandboxPath: "/sandbox/data"},
	}
	cfg.SandboxTransparent = false

	_, props := parseToolSchema(t, cfg)
	desc := propDescription(t, props, "file_path")

	if !strings.Contains(desc, "Sandbox path translation") {
		t.Error("expected file_path description to mention sandbox path translation when mounts configured")
	}
}

func TestSchemaBuilder_BuildToolDescription_FileReadDisabled(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.FileReadEnabled = false
	desc := BuildToolDescription(cfg)

	if !strings.Contains(desc, "content") {
		t.Error("expected description to mention content")
	}

	if strings.Contains(desc, "file_path") {
		t.Error("expected description to NOT mention file_path when FileReadEnabled=false")
	}

	if !strings.Contains(desc, "hostname") {
		t.Error("expected description to mention hostname")
	}
}

func TestSchemaBuilder_ExtensionDescription(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		fileReadOn   bool
		wantFilePath bool
	}{
		{
			name:         "file read enabled mentions file_path detection",
			fileReadOn:   true,
			wantFilePath: true,
		},
		{
			name:         "file read disabled omits file_path detection",
			fileReadOn:   false,
			wantFilePath: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := DefaultConfig()
			cfg.FileReadEnabled = tt.fileReadOn

			_, props := parseToolSchema(t, cfg)
			desc := propDescription(t, props, "extension")

			if tt.wantFilePath && !strings.Contains(desc, "file_path") {
				t.Error("expected extension description to mention file_path when file read enabled")
			}

			if !tt.wantFilePath && strings.Contains(desc, "file_path") {
				t.Error("expected extension description to NOT mention file_path when file read disabled")
			}
		})
	}
}

func TestSchemaBuilder_FilePathSecurityDescription(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		allowedPaths    []string
		disableBuiltin  bool
		blockedPaths    []blockedPathEntry
		wantAllowlist   bool
		wantBuiltin     bool
		wantUserBlocked bool
		wantNoRestrict  bool
	}{
		{
			name:           "allowlist + builtin enabled",
			allowedPaths:   []string{"/home/allowed"},
			disableBuiltin: false,
			wantAllowlist:  true,
			wantBuiltin:    true,
		},
		{
			name:           "allowlist + builtin disabled",
			allowedPaths:   []string{"/home/allowed"},
			disableBuiltin: true,
			wantAllowlist:  true,
			wantBuiltin:    false,
		},
		{
			name:            "allowlist + builtin enabled + user blocked paths",
			allowedPaths:    []string{"/home/allowed"},
			disableBuiltin:  false,
			blockedPaths:    []blockedPathEntry{blockedEntry("/etc")},
			wantAllowlist:   true,
			wantBuiltin:     true,
			wantUserBlocked: false,
		},
		{
			name:            "allowlist + builtin disabled + user blocked paths",
			allowedPaths:    []string{"/home/allowed"},
			disableBuiltin:  true,
			blockedPaths:    []blockedPathEntry{blockedEntry("/etc")},
			wantAllowlist:   true,
			wantBuiltin:     false,
			wantUserBlocked: false,
		},
		{
			name:            "no allowlist + builtin enabled + user blocked paths",
			allowedPaths:    nil,
			disableBuiltin:  false,
			blockedPaths:    []blockedPathEntry{blockedEntry("/etc"), blockedEntry("/proc")},
			wantAllowlist:   false,
			wantBuiltin:     true,
			wantUserBlocked: true,
		},
		{
			name:            "no allowlist + builtin enabled + no user blocked paths",
			allowedPaths:    nil,
			disableBuiltin:  false,
			blockedPaths:    nil,
			wantAllowlist:   false,
			wantBuiltin:     true,
			wantUserBlocked: false,
		},
		{
			name:            "no allowlist + builtin disabled + user blocked paths",
			allowedPaths:    nil,
			disableBuiltin:  true,
			blockedPaths:    []blockedPathEntry{blockedEntry("/etc")},
			wantUserBlocked: true,
		},
		{
			name:           "no allowlist + builtin disabled + no user blocked paths",
			allowedPaths:   nil,
			disableBuiltin: true,
			blockedPaths:   nil,
			wantNoRestrict: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := DefaultConfig()
			cfg.FileReadEnabled = true
			cfg.AllowedPaths = tt.allowedPaths
			cfg.DisableBuiltinBlocklist = tt.disableBuiltin
			cfg.BlockedPaths = tt.blockedPaths

			_, props := parseToolSchema(t, cfg)
			desc := propDescription(t, props, "file_path")

			if tt.wantAllowlist && !strings.Contains(desc, "ALLOWED_PATHS") {
				t.Error("expected description to mention ALLOWED_PATHS")
			}

			if tt.wantBuiltin && tt.wantAllowlist && !strings.Contains(desc, "Sensitive components remain blocked") {
				t.Error("expected description to mention sensitive components remain blocked")
			}

			if tt.wantBuiltin && !tt.wantAllowlist {
				if !strings.Contains(desc, "built-in blocklist") {
					t.Error("expected description to mention built-in blocklist")
				}

				if !strings.Contains(desc, "system paths (/etc, /proc, /sys, /dev)") {
					t.Error("expected description to mention blocked system paths")
				}

				if !strings.Contains(desc, "sensitive components") {
					t.Error("expected description to mention sensitive components")
				}
			}

			if !tt.wantBuiltin && (strings.Contains(desc, "built-in blocklist") ||
				strings.Contains(desc, "Sensitive components remain blocked")) {
				t.Error("expected description to NOT mention built-in protections when built-in blocklist is disabled")
			}

			if tt.wantUserBlocked && !strings.Contains(desc, "BLOCKED_PATHS") {
				t.Error("expected description to mention BLOCKED_PATHS")
			}

			if tt.wantNoRestrict {
				if !strings.Contains(desc, "No additional path restrictions") {
					t.Error("expected description to mention no additional restrictions")
				}

				if !strings.Contains(desc, "traversal") {
					t.Error("expected description to mention traversal protection remains active")
				}
			}

			if !tt.wantNoRestrict && strings.Contains(desc, "No additional path restrictions") {
				t.Error("expected description to NOT say no additional restrictions when other restrictions are active")
			}

			if tt.wantAllowlist && strings.Contains(desc, "Blocked system paths") {
				t.Error("expected description to NOT mention blocked system paths when ALLOWED_PATHS configured")
			}

			if tt.wantAllowlist && strings.Contains(desc, "BLOCKED_PATHS") {
				t.Error("expected description to NOT mention BLOCKED_PATHS " +
					"when ALLOWED_PATHS is configured (allowlist bypasses blocklist)")
			}

			if !tt.wantUserBlocked && !tt.wantAllowlist && strings.Contains(desc, "BLOCKED_PATHS") {
				t.Error("expected description to NOT mention BLOCKED_PATHS when no user-defined blocked paths exist")
			}
		})
	}
}
