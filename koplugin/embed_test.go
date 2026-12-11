package koplugin

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"regexp"
	"strings"
	"testing"
)

func readZipEntries(t *testing.T, data []byte) map[string]string {
	t.Helper()

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader failed: %v", err)
	}

	out := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %q: %v", f.Name, err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %q: %v", f.Name, err)
		}
		out[f.Name] = string(raw)
	}
	return out
}

func TestBuildZip_ExpectedEntriesAndConfig(t *testing.T) {
	archive, err := BuildZip("https://spine.example.com", "https://spine.example.com/opds", "alice", "s3cr3t")
	if err != nil {
		t.Fatalf("BuildZip failed: %v", err)
	}

	entries := readZipEntries(t, archive)

	required := []string{
		"spine.koplugin/_meta.lua",
		"spine.koplugin/main.lua",
		"spine.koplugin/README.md",
		"spine.koplugin/spine_config.lua",
	}
	for _, name := range required {
		content, ok := entries[name]
		if !ok {
			t.Fatalf("expected zip entry %q not found; got keys: %v", name, keysOf(entries))
		}
		if len(content) == 0 {
			t.Fatalf("expected zip entry %q to be non-empty", name)
		}
	}

	cfg := entries["spine.koplugin/spine_config.lua"]
	for _, want := range []string{
		`server_url = "https://spine.example.com",`,
		`opds_url = "https://spine.example.com/opds",`,
		`username = "alice",`,
		`password = "s3cr3t",`,
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("spine_config.lua missing %q\ngot:\n%s", want, cfg)
		}
	}
}

func TestBuildZip_EmptyOptionalFieldsOmitted(t *testing.T) {
	archive, err := BuildZip("https://spine.example.com", "", "alice", "")
	if err != nil {
		t.Fatalf("BuildZip failed: %v", err)
	}

	entries := readZipEntries(t, archive)
	cfg := entries["spine.koplugin/spine_config.lua"]

	if strings.Contains(cfg, "opds_url =") {
		t.Errorf("expected empty opds_url to be omitted from spine_config.lua, got:\n%s", cfg)
	}
	if strings.Contains(cfg, "password =") {
		t.Errorf("expected empty password to be omitted from spine_config.lua, got:\n%s", cfg)
	}
	if !strings.Contains(cfg, `server_url = "https://spine.example.com",`) {
		t.Errorf("expected server_url in spine_config.lua, got:\n%s", cfg)
	}
	if !strings.Contains(cfg, `username = "alice",`) {
		t.Errorf("expected username in spine_config.lua, got:\n%s", cfg)
	}
}

func TestBuildZip_EmptyPasswordPreservesOPDSURL(t *testing.T) {
	archive, err := BuildZip("https://spine.example.com", "https://spine.example.com/opds", "alice", "")
	if err != nil {
		t.Fatalf("BuildZip failed: %v", err)
	}

	entries := readZipEntries(t, archive)
	cfg := entries["spine.koplugin/spine_config.lua"]

	if strings.Contains(cfg, "password =") {
		t.Errorf("expected empty password to be omitted from spine_config.lua, got:\n%s", cfg)
	}
	if !strings.Contains(cfg, `opds_url = "https://spine.example.com/opds",`) {
		t.Errorf("expected opds_url in spine_config.lua, got:\n%s", cfg)
	}
}

func TestBuildZip_LuaEscaping(t *testing.T) {
	weirdURL := "https://spine.example.com/\"quoted\"\\path\nline2"
	weirdOPDS := "https://spine.example.com/opds?q=\"a\\b\"\r\n\t\x01"
	weirdUser := "bob\\admin\"1\r\n\t"
	weirdPass := "p\"a\\s\ns\x001"

	archive, err := BuildZip(weirdURL, weirdOPDS, weirdUser, weirdPass)
	if err != nil {
		t.Fatalf("BuildZip failed: %v", err)
	}

	entries := readZipEntries(t, archive)
	cfg := entries["spine.koplugin/spine_config.lua"]

	wantURL := `server_url = "https://spine.example.com/\"quoted\"\\path\nline2",`
	wantOPDS := `opds_url = "https://spine.example.com/opds?q=\"a\\b\"\r\n\t\001",`
	wantUser := `username = "bob\\admin\"1\r\n\t",`
	wantPass := `password = "p\"a\\s\ns\0001",`

	for _, want := range []string{wantURL, wantOPDS, wantUser, wantPass} {
		if !strings.Contains(cfg, want) {
			t.Errorf("spine_config.lua missing escaped line %s\ngot:\n%s", want, cfg)
		}
	}

	// Ensure no unescaped raw newlines leaked inside string literals.
	lines := strings.Split(strings.TrimSpace(cfg), "\n")
	if len(lines) != 7 {
		t.Errorf("expected exactly 7 lines in spine_config.lua (no raw newlines in values), got %d:\n%s", len(lines), cfg)
	}
}

func TestPluginVersion(t *testing.T) {
	v := PluginVersion()
	if v == "" {
		t.Fatalf("PluginVersion() returned empty string")
	}
	semverRe := regexp.MustCompile(`^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$`)
	if !semverRe.MatchString(v) {
		t.Fatalf("PluginVersion() = %q, want valid semver", v)
	}
}

func TestPluginFiles(t *testing.T) {
	files, err := PluginFiles()
	if err != nil {
		t.Fatalf("PluginFiles() failed: %v", err)
	}

	wantOrder := []string{"_meta.lua", "main.lua", "README.md"}
	if len(files) != len(wantOrder) {
		t.Fatalf("PluginFiles() returned %d files, want %d", len(files), len(wantOrder))
	}

	hex64Re := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for i, f := range files {
		if f.Name != wantOrder[i] {
			t.Errorf("files[%d].Name = %q, want %q", i, f.Name, wantOrder[i])
		}
		if f.Name == "config.lua" || f.Name == "spine_config.lua" {
			t.Fatalf("PluginFiles() must never include config file %q", f.Name)
		}
		if f.Size <= 0 || f.Size != len(f.Content) {
			t.Errorf("files[%d] (%s): Size=%d, len(Content)=%d", i, f.Name, f.Size, len(f.Content))
		}
		if !hex64Re.MatchString(f.SHA256) {
			t.Errorf("files[%d] (%s): SHA256=%q is not valid 64-char lowercase hex", i, f.Name, f.SHA256)
		}
		sum := sha256.Sum256(f.Content)
		if got := hex.EncodeToString(sum[:]); got != f.SHA256 {
			t.Errorf("files[%d] (%s): SHA256=%q does not match content hash %q", i, f.Name, f.SHA256, got)
		}
	}
}

func TestPluginFileByName(t *testing.T) {
	for _, allowed := range []string{"_meta.lua", "main.lua", "README.md"} {
		t.Run("accepts_"+allowed, func(t *testing.T) {
			f, ok := PluginFileByName(allowed)
			if !ok || f == nil {
				t.Fatalf("PluginFileByName(%q) = (%v, %v), want non-nil, true", allowed, f, ok)
			}
			if f.Name != allowed {
				t.Errorf("Name = %q, want %q", f.Name, allowed)
			}
			if f.Size <= 0 || f.Size != len(f.Content) {
				t.Errorf("Size=%d, len(Content)=%d", f.Size, len(f.Content))
			}
			sum := sha256.Sum256(f.Content)
			if got := hex.EncodeToString(sum[:]); got != f.SHA256 {
				t.Errorf("SHA256=%q, want %q", f.SHA256, got)
			}
		})
	}

	rejected := []string{
		"",
		"config.lua",
		"spine_config.lua",
		"../embed.go",
		"..\\embed.go",
		"spine.koplugin/main.lua",
		"/main.lua",
		"unknown.lua",
	}
	for _, name := range rejected {
		t.Run("rejects_"+name, func(t *testing.T) {
			f, ok := PluginFileByName(name)
			if ok || f != nil {
				t.Fatalf("PluginFileByName(%q) = (%+v, %v), want (nil, false)", name, f, ok)
			}
		})
	}
}

func keysOf(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
