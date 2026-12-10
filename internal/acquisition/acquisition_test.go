package acquisition

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestDetectFormat(t *testing.T) {
	tests := []struct {
		title string
		want  string
	}{
		{"Frank Herbert - Dune [EPUB]", "epub"},
		{"Frank Herbert - Dune.kepub.epub", "kepub"},
		{"Frank Herbert - Dune [KEPUB]", "kepub"},
		{"Frank Herbert - Dune (MOBI, EPUB)", "epub"},
		{"Frank Herbert - Dune [AZW3]", "azw3"},
		{"Frank Herbert - Dune (Retail MOBI)", "mobi"},
		{"Frank Herbert - Dune [PDF]", "pdf"},
		{"Plato - The Republic", ""},
		{"Unknown Release Without Format", ""},
	}

	for _, tc := range tests {
		if got := DetectFormat(tc.title); got != tc.want {
			t.Errorf("DetectFormat(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}
}

func TestParseMAMFlags(t *testing.T) {
	tests := []struct {
		name   string
		flags  []string
		wantFL bool
		wantVP bool
	}{
		{"empty", nil, false, false},
		{"freeleech", []string{"freeleech"}, true, false},
		{"FreeLeech and VIP", []string{"G_Freeleech", "VIP"}, true, true},
		{"short FL token", []string{"personal_fl"}, true, false},
		{"exact FL", []string{"FL"}, true, false},
		{"vip only", []string{"mam_vip"}, false, true},
		{"non-matching substring offline", []string{"offline", "verified"}, false, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fl, vip := ParseMAMFlags(tc.flags)
			if fl != tc.wantFL || vip != tc.wantVP {
				t.Errorf("ParseMAMFlags(%v) = (fl=%v, vip=%v), want (fl=%v, vip=%v)",
					tc.flags, fl, vip, tc.wantFL, tc.wantVP)
			}
		})
	}
}

func TestRankReleases(t *testing.T) {
	releases := []model.ProwlarrRelease{
		{Title: "pdf-fl-100", Format: "pdf", Freeleech: true, Seeders: 100},
		{Title: "epub-nofl-50", Format: "epub", Freeleech: false, Seeders: 50},
		{Title: "azw3-fl-80", Format: "azw3", Freeleech: true, Seeders: 80},
		{Title: "epub-fl-10", Format: "epub", Freeleech: true, Seeders: 10},
		{Title: "epub-fl-40", Format: "epub", Freeleech: true, Seeders: 40},
		{Title: "kepub-fl-25", Format: "kepub", Freeleech: true, Seeders: 25},
		{Title: "epub-nofl-5", Format: "epub", Freeleech: false, Seeders: 5},
	}

	RankReleases(releases)

	wantOrder := []string{
		"epub-fl-40",
		"kepub-fl-25",
		"epub-fl-10",
		"epub-nofl-50",
		"epub-nofl-5",
		"pdf-fl-100",
		"azw3-fl-80",
	}

	for i, want := range wantOrder {
		if releases[i].Title != want {
			t.Fatalf("position %d: got %q, want %q (full order: %v)", i, releases[i].Title, want, releaseTitles(releases))
		}
	}
}

func releaseTitles(rs []model.ProwlarrRelease) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Title
	}
	return out
}

func TestDiscoverEPUBs(t *testing.T) {
	t.Run("single epub file", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "Dune.epub")
		if err := os.WriteFile(p, []byte("epub-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}

		cands, err := DiscoverEPUBs(p, filepath.Join(dir, "extract"))
		if err != nil {
			t.Fatalf("DiscoverEPUBs failed: %v", err)
		}
		if len(cands) != 1 || cands[0].Path != p || cands[0].Name != "Dune.epub" || cands[0].Format != "epub" || cands[0].SizeBytes != 10 {
			t.Fatalf("unexpected candidates: %+v", cands)
		}
	})

	t.Run("single kepub.epub file", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "Dune.kepub.epub")
		if err := os.WriteFile(p, []byte("kepub"), 0o644); err != nil {
			t.Fatal(err)
		}

		cands, err := DiscoverEPUBs(p, filepath.Join(dir, "extract"))
		if err != nil {
			t.Fatalf("DiscoverEPUBs failed: %v", err)
		}
		if len(cands) != 1 || cands[0].Format != "kepub" {
			t.Fatalf("unexpected candidates: %+v", cands)
		}
	})

	t.Run("multi-epub series pack folder ignores non-epub formats", func(t *testing.T) {
		dir := t.TempDir()
		packDir := filepath.Join(dir, "Dune Series")
		subDir := filepath.Join(packDir, "Book 2")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}

		mustWrite(t, filepath.Join(packDir, "01 - Dune.epub"), "book1")
		mustWrite(t, filepath.Join(subDir, "02 - Dune Messiah.EPUB"), "book2")
		mustWrite(t, filepath.Join(packDir, "01 - Dune.mobi"), "mobi-copy")
		mustWrite(t, filepath.Join(packDir, "readme.txt"), "info")

		cands, err := DiscoverEPUBs(packDir, filepath.Join(dir, "extract"))
		if err != nil {
			t.Fatalf("DiscoverEPUBs failed: %v", err)
		}
		if len(cands) != 2 {
			t.Fatalf("expected 2 epub candidates, got %d: %+v", len(cands), cands)
		}
		if cands[0].Name != "01 - Dune.epub" || cands[1].Name != "02 - Dune Messiah.EPUB" {
			t.Fatalf("unexpected candidates: %+v", cands)
		}
	})

	t.Run("folder with only non-epub ebooks reports them for needs_review", func(t *testing.T) {
		dir := t.TempDir()
		packDir := filepath.Join(dir, "KindlePack")
		if err := os.MkdirAll(packDir, 0o755); err != nil {
			t.Fatal(err)
		}

		mustWrite(t, filepath.Join(packDir, "Book.azw3"), "azw3")
		mustWrite(t, filepath.Join(packDir, "Manual.pdf"), "pdf")

		cands, err := DiscoverEPUBs(packDir, filepath.Join(dir, "extract"))
		if err != nil {
			t.Fatalf("DiscoverEPUBs failed: %v", err)
		}
		if len(cands) != 2 {
			t.Fatalf("expected 2 non-epub fallback candidates, got %+v", cands)
		}
		if cands[0].Format != "azw3" || cands[1].Format != "pdf" {
			t.Fatalf("unexpected fallback formats: %+v", cands)
		}
	})

	t.Run("zip archive containing epubs", func(t *testing.T) {
		dir := t.TempDir()
		zipPath := filepath.Join(dir, "bundle.zip")
		extractDir := filepath.Join(dir, "extracted")

		makeTestZip(t, zipPath, map[string]string{
			"series/01 - Book One.epub": "epub-one",
			"series/02 - Book Two.epub": "epub-two",
			"series/cover.jpg":          "not-an-epub",
			"__MACOSX/._01.epub":        "appledouble",
		})

		cands, err := DiscoverEPUBs(zipPath, extractDir)
		if err != nil {
			t.Fatalf("DiscoverEPUBs failed: %v", err)
		}
		if len(cands) != 2 {
			t.Fatalf("expected 2 extracted epubs, got %d: %+v", len(cands), cands)
		}
		for _, c := range cands {
			if c.Format != "epub" {
				t.Errorf("expected epub format, got %q", c.Format)
			}
			if _, err := os.Stat(c.Path); err != nil {
				t.Errorf("extracted candidate %q does not exist: %v", c.Path, err)
			}
		}
	})

	t.Run("zip slip rejection", func(t *testing.T) {
		cases := []struct {
			name      string
			entryName string
		}{
			{"relative parent traversal", "../../evil.epub"},
			{"nested parent traversal", "books/../../../escape.epub"},
			{"windows backslash traversal", `..\..\evil.epub`},
			{"absolute path", "/tmp/evil.epub"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				zipPath := filepath.Join(dir, "malicious.zip")
				extractDir := filepath.Join(dir, "sub", "extract")

				makeTestZip(t, zipPath, map[string]string{
					tc.entryName: "pwned",
				})

				cands, err := DiscoverEPUBs(zipPath, extractDir)
				if !errors.Is(err, ErrZipSlip) {
					t.Fatalf("expected ErrZipSlip for %q, got cands=%+v err=%v", tc.entryName, cands, err)
				}
				// Ensure nothing escaped into dir.
				if _, statErr := os.Stat(filepath.Join(dir, "evil.epub")); statErr == nil {
					t.Fatalf("zip slip file was written outside extractDir!")
				}
			})
		}
	})

	t.Run("rar archive containing epub and kepub", func(t *testing.T) {
		dir := t.TempDir()
		rarPath := filepath.Join(dir, "bundle.rar")
		extractDir := filepath.Join(dir, "extracted-rar")

		makeTestRAR4(t, rarPath, map[string]string{
			"series/01 - Book One.epub":       "rar-epub-one",
			"series/02 - Book Two.kepub.epub": "rar-kepub-two",
			"series/notes.txt":                "ignore me",
			"__MACOSX/._01.epub":              "appledouble",
		})

		cands, err := DiscoverEPUBs(rarPath, extractDir)
		if err != nil {
			t.Fatalf("DiscoverEPUBs(rar) failed: %v", err)
		}
		if len(cands) != 2 {
			t.Fatalf("expected 2 extracted epubs from rar, got %d: %+v", len(cands), cands)
		}
		if cands[0].Name != "01 - Book One.epub" || cands[0].Format != "epub" {
			t.Errorf("unexpected cand[0]: %+v", cands[0])
		}
		if cands[1].Name != "02 - Book Two.kepub.epub" || cands[1].Format != "kepub" {
			t.Errorf("unexpected cand[1]: %+v", cands[1])
		}
		gotBody, err := os.ReadFile(cands[0].Path)
		if err != nil || string(gotBody) != "rar-epub-one" {
			t.Errorf("unexpected extracted content for cand[0]: %q (err=%v)", string(gotBody), err)
		}
	})

	t.Run("rar archive inside torrent directory", func(t *testing.T) {
		dir := t.TempDir()
		torrentDir := filepath.Join(dir, "TorrentRelease")
		if err := os.MkdirAll(torrentDir, 0o755); err != nil {
			t.Fatal(err)
		}
		rarPath := filepath.Join(torrentDir, "release.rar")
		makeTestRAR4(t, rarPath, map[string]string{
			"Dune.epub": "dune-epub-bytes",
		})

		cands, err := DiscoverEPUBs(torrentDir, filepath.Join(dir, "extract"))
		if err != nil {
			t.Fatalf("DiscoverEPUBs(dir with rar) failed: %v", err)
		}
		if len(cands) != 1 || cands[0].Name != "Dune.epub" || cands[0].Format != "epub" {
			t.Fatalf("unexpected candidates from dir with rar: %+v", cands)
		}
		gotBody, err := os.ReadFile(cands[0].Path)
		if err != nil || string(gotBody) != "dune-epub-bytes" {
			t.Errorf("unexpected extracted content: %q (err=%v)", string(gotBody), err)
		}
	})

	t.Run("rar path traversal rejection", func(t *testing.T) {
		cases := []struct {
			name      string
			entryName string
		}{
			{"relative parent traversal", "../../evil.epub"},
			{"nested parent traversal", "books/../../../escape.epub"},
			{"windows backslash traversal", `..\..\evil.epub`},
			{"absolute path", "/tmp/evil.epub"},
			{"windows drive prefix", `C:\evil.epub`},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				rarPath := filepath.Join(dir, "malicious.rar")
				extractDir := filepath.Join(dir, "sub", "extract")

				makeTestRAR4(t, rarPath, map[string]string{
					"benign.epub": "ok",
					tc.entryName:  "pwned",
				})

				cands, err := DiscoverEPUBs(rarPath, extractDir)
				if !errors.Is(err, ErrZipSlip) {
					t.Fatalf("expected ErrZipSlip for RAR entry %q, got cands=%+v err=%v", tc.entryName, cands, err)
				}
				if _, statErr := os.Stat(filepath.Join(dir, "evil.epub")); statErr == nil {
					t.Fatalf("rar traversal file was written outside extractDir!")
				}
				// Pass-1 validation must prevent even benign entries from being extracted when archive is malicious.
				if _, statErr := os.Stat(filepath.Join(extractDir, "benign.epub")); statErr == nil {
					t.Fatalf("benign entry should not be written from a malicious archive!")
				}
			})
		}
	})
}

func TestValidateArchiveEntryPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "extract")

	valid := []string{
		"book.epub",
		"sub/dir/book.kepub.epub",
		`nested\book.epub`,
	}
	for _, entry := range valid {
		if _, err := validateZipEntryPath(root, entry); err != nil {
			t.Errorf("validateZipEntryPath(%q) unexpected error: %v", entry, err)
		}
	}

	invalid := []string{
		"",
		"/etc/passwd",
		"../evil.epub",
		"a/b/../../../evil.epub",
		`..\..\evil.epub`,
		`C:/Windows/evil.epub`,
		`D:evil.epub`,
	}
	for _, entry := range invalid {
		if _, err := validateZipEntryPath(root, entry); !errors.Is(err, ErrZipSlip) {
			t.Errorf("validateZipEntryPath(%q) = %v, want ErrZipSlip", entry, err)
		}
	}
}

func TestDownloadTorrentMagnetAndFilename(t *testing.T) {
	p := &ProwlarrClient{}
	magnet := "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Dune"
	data, fname, gotMagnet, err := p.DownloadTorrent(context.Background(), "  "+magnet+"  ")
	if err != nil {
		t.Fatalf("DownloadTorrent(magnet) unexpected err: %v", err)
	}
	if data != nil || fname != "" || gotMagnet != magnet {
		t.Fatalf("got (%v, %q, %q), want (nil, \"\", %q)", data, fname, gotMagnet, magnet)
	}

	if got := parseTorrentFilename(`attachment; filename="Frank Herbert - Dune.torrent"`); got != "Frank Herbert - Dune.torrent" {
		t.Errorf("parseTorrentFilename got %q", got)
	}
	if got := parseTorrentFilename(`attachment; filename="../../evil.torrent"`); got != "evil.torrent" {
		t.Errorf("parseTorrentFilename path strip got %q", got)
	}
	if got := parseTorrentFilename(""); got != "release.torrent" {
		t.Errorf("parseTorrentFilename fallback got %q", got)
	}
}

func TestQBitAPIKeyAuthMode(t *testing.T) {
	if got := formatQBitBearer("qbt_abc123"); got != "Bearer qbt_abc123" {
		t.Errorf("formatQBitBearer raw = %q", got)
	}
	if got := formatQBitBearer("Bearer qbt_abc123"); got != "Bearer qbt_abc123" {
		t.Errorf("formatQBitBearer bearer = %q", got)
	}
	if got := formatQBitBearer("   "); got != "" {
		t.Errorf("formatQBitBearer blank = %q", got)
	}

	c := NewQBitClient(config.QBittorrentConfig{
		URL:      "http://qbittorrent-books:8080",
		APIKey:   "qbt_secretkey123",
		Username: "admin",
		Password: "ignored-when-api-key-set",
	}, nil)
	if !c.usesAPIKey() {
		t.Fatalf("expected usesAPIKey()=true")
	}
	if c.hasCredentials() {
		t.Fatalf("expected hasCredentials()=false when API key is set so cookie login is bypassed")
	}
}

// makeTestRAR4 writes a minimal valid RAR4 (store/uncompressed) archive for unit testing.
func makeTestRAR4(t *testing.T, rarPath string, entries map[string]string) {
	t.Helper()
	var buf bytes.Buffer

	// RAR 1.5-4.x marker block
	buf.Write([]byte{0x52, 0x61, 0x72, 0x21, 0x1a, 0x07, 0x00})

	// Main archive header (type 0x73, size 13)
	mainHdr := make([]byte, 13)
	mainHdr[2] = 0x73
	binary.LittleEndian.PutUint16(mainHdr[3:5], 0x0000)
	binary.LittleEndian.PutUint16(mainHdr[5:7], 13)
	binary.LittleEndian.PutUint16(mainHdr[0:2], uint16(crc32.ChecksumIEEE(mainHdr[2:])&0xffff))
	buf.Write(mainHdr)

	// Deterministic entry order
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		body := []byte(entries[name])
		nameBytes := []byte(name)
		hdrSize := 32 + len(nameBytes)
		hdr := make([]byte, hdrSize)
		hdr[2] = 0x74                                                // FILE_HEAD
		binary.LittleEndian.PutUint16(hdr[3:5], 0x8000)              // LONG_BLOCK (ADD_SIZE present)
		binary.LittleEndian.PutUint16(hdr[5:7], uint16(hdrSize))     // HEAD_SIZE
		binary.LittleEndian.PutUint32(hdr[7:11], uint32(len(body)))  // PACK_SIZE
		binary.LittleEndian.PutUint32(hdr[11:15], uint32(len(body))) // UNP_SIZE
		hdr[15] = 3                                                  // HOST_OS = Unix
		binary.LittleEndian.PutUint32(hdr[16:20], crc32.ChecksumIEEE(body))
		binary.LittleEndian.PutUint32(hdr[20:24], 0) // FTIME
		hdr[24] = 29                                 // UNP_VER
		hdr[25] = 0x30                               // METHOD = Store
		binary.LittleEndian.PutUint16(hdr[26:28], uint16(len(nameBytes)))
		binary.LittleEndian.PutUint32(hdr[28:32], 0o100644) // ATTR
		copy(hdr[32:], nameBytes)
		binary.LittleEndian.PutUint16(hdr[0:2], uint16(crc32.ChecksumIEEE(hdr[2:])&0xffff))

		buf.Write(hdr)
		buf.Write(body)
	}

	// End of archive header (type 0x7b, size 7)
	endHdr := make([]byte, 7)
	endHdr[2] = 0x7b
	binary.LittleEndian.PutUint16(endHdr[3:5], 0x4000)
	binary.LittleEndian.PutUint16(endHdr[5:7], 7)
	binary.LittleEndian.PutUint16(endHdr[0:2], uint16(crc32.ChecksumIEEE(endHdr[2:])&0xffff))
	buf.Write(endHdr)

	if err := os.WriteFile(rarPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeTestZip(t *testing.T, zipPath string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}
