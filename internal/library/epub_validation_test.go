package library

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/unicode"
)

func TestValidateUTF16Spine(t *testing.T) {
	const declaration = `<?xml version="1.0" encoding="UTF-16"?>`
	const chapter = `<html xmlns="http://www.w3.org/1999/xhtml"><body>Café&nbsp;😀</body></html>`
	for _, tc := range []struct {
		name  string
		order unicode.Endianness
		bom   unicode.BOMPolicy
	}{
		{name: "LE", order: unicode.LittleEndian, bom: unicode.UseBOM},
		{name: "BE", order: unicode.BigEndian, bom: unicode.UseBOM},
		{name: "no BOM", order: unicode.LittleEndian, bom: unicode.IgnoreBOM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := unicode.UTF16(tc.order, tc.bom).NewEncoder().Bytes([]byte(declaration + chapter))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readEPUBMetadata(spineFixture(t, data)); err != nil {
				t.Fatal(err)
			}
		})
	}

	enc := unicode.UTF16(unicode.BigEndian, unicode.UseBOM)
	badRoot, err := enc.NewEncoder().Bytes([]byte(declaration + `<book/>`))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateEPUB(spineFixture(t, badRoot)); err == nil || !strings.Contains(err.Error(), "invalid spine document") {
		t.Errorf("wrong root: %v", err)
	}

	// Corrupt only trailing whitespace, beyond the XML decoder's read-ahead.
	data, err := enc.NewEncoder().Bytes([]byte(declaration + chapter + strings.Repeat(" ", 16384)))
	if err != nil {
		t.Fatal(err)
	}
	file := spineFixture(t, data)
	archive, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(archive, data)
	if start < 0 {
		t.Fatal("stored chapter not found")
	}
	archive[start+len(data)-1] = '\t'
	if err := os.WriteFile(file, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateEPUB(file); !errors.Is(err, zip.ErrChecksum) {
		t.Errorf("corrupt chapter: %v, want CRC failure", err)
	}
}

func spineFixture(t *testing.T, chapter []byte) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) {
		t.Helper()
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	add("mimetype", []byte("application/epub+zip"))
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>`))
	add("book.opf", []byte(`<package><metadata/><manifest>
		<item id="ch" href="ch.xhtml" media-type="application/xhtml+xml"/>
		</manifest><spine><itemref idref="ch"/></spine></package>`))
	add("ch.xhtml", chapter)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "book.epub")
	if err := os.WriteFile(file, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}
