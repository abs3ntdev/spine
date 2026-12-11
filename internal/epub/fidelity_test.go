package epub

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf16"
)

func TestBakePrefixedPackage(t *testing.T) {
	const opf = `http://www.idpf.org/2007/opf`
	const dc = `http://purl.org/dc/elements/1.1/`
	for _, version := range []string{"2.0", "3.0"} {
		t.Run(version, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "book.epub")
			// This UUID contains exactly thirteen digits, but is not an ISBN.
			const uid = "urn:uuid:97812345-6789-4abc-abcd-abcdefabcdef"
			pkg := `<p:package xmlns:p="` + opf + `" version="` + version + `" unique-identifier="uid">
<p:metadata xmlns:d="` + dc + `" xmlns:dc="urn:other">
  <d:identifier id="uid">` + uid + `</d:identifier>
  <d:identifier id="isbn">978-0-441-17271-9</d:identifier>
  <dc:title>Foreign</dc:title><d:title>Old</d:title><d:language>en</d:language>
</p:metadata>
<p:manifest><p:item id="ch" href="ch.xhtml" media-type="application/xhtml+xml"/></p:manifest>
<p:spine><p:itemref idref="ch"/></p:spine></p:package>`
			data := buildZipBytes(t, map[string]string{"book.opf": pkg, "ch.xhtml": fixtureChapter0})
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
			idx := 3.5
			meta := Metadata{Title: "New", SeriesName: "One & Two", SeriesIndex: &idx,
				ISBN13: "9780593098233", CoverData: makeTestPNG(t, 30, 40)}
			// Bake twice to cover both addition and replacement without duplicate markers.
			for range 2 {
				if err := BakeMetadata(file, file, meta); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ParseMetadata(file)
			if err != nil {
				t.Fatal(err)
			}
			if got.ISBN13 != meta.ISBN13 || got.Title != meta.Title || !bytes.Equal(got.CoverData, meta.CoverData) {
				t.Errorf("round trip: title=%q ISBN=%q cover length=%d", got.Title, got.ISBN13, len(got.CoverData))
			}
			if got.SeriesName != meta.SeriesName || got.SeriesIndex == nil || *got.SeriesIndex != idx {
				t.Errorf("series round trip: %q %v", got.SeriesName, got.SeriesIndex)
			}
			zr, err := zip.OpenReader(file)
			if err != nil {
				t.Fatal(err)
			}
			defer zr.Close()
			data, err = readZipEntry(&zr.Reader, "book.opf")
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Version string `xml:"version,attr"`
				UID     string `xml:"unique-identifier,attr"`
				IDs     []struct {
					ID    string `xml:"id,attr"`
					Value string `xml:",chardata"`
				} `xml:"metadata>identifier"`
				Titles []struct {
					XMLName xml.Name
					Value   string `xml:",chardata"`
				} `xml:"metadata>title"`
				Meta []struct {
					XMLName  xml.Name
					Property string `xml:"property,attr"`
					Value    string `xml:",chardata"`
				} `xml:"metadata>meta"`
				Items []struct {
					XMLName xml.Name
					Props   string `xml:"properties,attr"`
				} `xml:"manifest>item"`
			}
			if err := xml.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			if doc.Version != version || len(doc.IDs) != 2 || doc.UID != doc.IDs[0].ID || doc.IDs[0].Value != uid {
				t.Errorf("package identity changed: %s", data)
			}
			titles := make(map[string]string)
			for _, title := range doc.Titles {
				titles[title.XMLName.Space] = title.Value
			}
			if titles[dc] != meta.Title || titles["urn:other"] != "Foreign" {
				t.Errorf("wrong title namespaces: %v", titles)
			}
			var collections, modified, covers int
			for _, m := range doc.Meta {
				if m.XMLName.Space != opf || (version == "2.0" && m.Property != "") {
					t.Errorf("wrong meta for EPUB %s: %+v", version, m)
				}
				switch m.Property {
				case "belongs-to-collection":
					collections++
				case "dcterms:modified":
					modified++
					if _, err := time.Parse(time.RFC3339, m.Value); err != nil {
						t.Error(err)
					}
				}
			}
			for _, item := range doc.Items {
				if item.XMLName.Space != opf || (version == "2.0" && item.Props != "") {
					t.Errorf("wrong manifest item: %+v", item)
				}
				if item.Props == "cover-image" {
					covers++
				}
			}
			if version == "3.0" && (collections != 1 || modified != 1 || covers != 1) {
				t.Errorf("wrong EPUB 3 metadata: %s", data)
			}
		})
	}
}

func TestBakeISBNPreservesPackageIdentifier(t *testing.T) {
	const original = "9780441172719"
	file := filepath.Join(t.TempDir(), "book.epub")
	buildSyntheticEPUB(t, file, syntheticEPUBSpec{
		isbn:     original,
		chapters: map[string][]byte{"chapter.xhtml": []byte(fixtureChapter0)},
	})
	// Re-saving the original needs no duplicate; subsequent edits must reuse the separate ISBN.
	for _, isbn := range []string{original, "9780593098233", "9780441478125", original} {
		if err := BakeMetadata(file, file, Metadata{ISBN13: isbn}); err != nil {
			t.Fatal(err)
		}
		got, err := ParseMetadata(file)
		if err != nil {
			t.Fatal(err)
		}
		if got.ISBN13 != isbn {
			t.Errorf("parsed ISBN = %q, want %q", got.ISBN13, isbn)
		}
		zr, err := zip.OpenReader(file)
		if err != nil {
			t.Fatal(err)
		}
		opf, err := readZipEntry(&zr.Reader, "OEBPS/content.opf")
		zr.Close()
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			UID string `xml:"unique-identifier,attr"`
			IDs []struct {
				ID    string `xml:"id,attr"`
				Value string `xml:",chardata"`
			} `xml:"metadata>identifier"`
		}
		if err := xml.Unmarshal(opf, &doc); err != nil {
			t.Fatal(err)
		}
		var packageID string
		others := []string{}
		for _, id := range doc.IDs {
			if id.ID == doc.UID {
				packageID = id.Value
			} else {
				others = append(others, id.Value)
			}
		}
		if doc.UID != "bookid" || packageID != "urn:isbn:"+original {
			t.Fatalf("package identifier changed: %+v", doc)
		}
		if isbn == original {
			if len(doc.IDs) != 1 {
				t.Errorf("duplicated original ISBN: %+v", doc.IDs)
			}
		} else if len(others) != 1 || others[0] != "urn:isbn:"+isbn {
			t.Errorf("expected separate ISBN %q: %+v", isbn, doc.IDs)
		}
	}
}

func TestPiccoTransparentPNG(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 300, 120))
	for y := range 120 {
		for x := 100; x < 300; x++ {
			a := uint8(128)
			if x >= 200 {
				a = 255
			}
			img.SetNRGBA(x, y, color.NRGBA{A: a})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src.epub"), filepath.Join(dir, "dst.epub")
	buildSyntheticEPUB(t, src, syntheticEPUBSpec{extraImages: map[string][]byte{"ink.png": buf.Bytes()}})
	if err := OptimizeForPicco(src, dst, 75); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	data, err := readZipEntry(&zr.Reader, "OEBPS/ink.png")
	if err != nil {
		t.Fatal(err)
	}
	out, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if out.Bounds().Dx() != 75 || out.ColorModel() != color.GrayModel {
		t.Fatal("PNG was not scaled to grayscale")
	}
	for x, want := range map[int]uint8{10: 255, 35: 127, 60: 0} {
		if got := out.At(x, 10).(color.Gray).Y; got != want {
			t.Errorf("gray at %d = %d, want %d", x, got, want)
		}
	}
}

func TestUTF16XHTML(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		var buf bytes.Buffer
		xhtml := `<?xml version="1.0" encoding="UTF-16"?><html><body><p>Café 😀<a id="a"/>尾</p></body></html>`
		if err := binary.Write(&buf, order, utf16.Encode([]rune("\ufeff"+xhtml))); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "utf16.epub")
		buildSyntheticEPUB(t, file, syntheticEPUBSpec{chapters: map[string][]byte{"chapter.xhtml": buf.Bytes()}})
		book, err := OpenBookDOM(file)
		if err != nil {
			t.Fatal(err)
		}
		pos := ResolveXPointerPosition(book, "/body/DocFragment[1]/body/p/text()[2].0")
		if book.TotalChars != 7 || pos == nil || pos.CharOffset != 6 || pos.ContextSnippet != "Café 😀尾" {
			t.Errorf("%s: %d runes, position %+v", order, book.TotalChars, pos)
		}
	}
}

func TestCorruptZipMember(t *testing.T) {
	const pkg = `<package><metadata><meta name="cover" content="img"/></metadata>
<manifest><item id="ch" href="ch.xhtml"/><item id="img" href="cover.png"/></manifest>
<spine><itemref idref="ch"/></spine></package>`
	for _, member := range []string{"ch.xhtml", "cover.png"} {
		t.Run(member, func(t *testing.T) {
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			writeTestZipEntry(t, zw, "book.opf", []byte(pkg))
			if err := writeStoredBytes(zw, member, []byte("stored member data")); err != nil {
				t.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			data := buf.Bytes()
			data[bytes.Index(data, []byte("stored member data"))] ^= 1
			file := filepath.Join(t.TempDir(), "bad.epub")
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			if member == "ch.xhtml" {
				_, err = OpenBookDOM(file)
			} else {
				_, err = ParseMetadata(file)
			}
			if !errors.Is(err, zip.ErrChecksum) {
				t.Fatalf("corrupt entry should not be treated as missing: %v", err)
			}
		})
	}
}

func TestStrictZipPathClosesFile(t *testing.T) {
	t.Setenv("GODEBUG", "zipinsecurepath=0")
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src.epub"), filepath.Join(dir, "dst.epub")
	if err := os.WriteFile(src, buildZipBytes(t, map[string]string{"../bad": "x"}), 0o600); err != nil {
		t.Fatal(err)
	}
	_, parseErr := ParseMetadata(src)
	_, domErr := OpenBookDOM(src)
	for _, err := range []error{parseErr, domErr, BakeMetadata(src, dst, Metadata{}), OptimizeForPicco(src, dst, 10)} {
		if !errors.Is(err, zip.ErrInsecurePath) {
			t.Fatalf("expected insecure path rejection, got %v", err)
		}
	}
	// On Linux check the rejected archive itself, not the process-wide FD count.
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("cannot inspect file descriptors")
	}
	for _, fd := range fds {
		if name, _ := os.Readlink(filepath.Join("/proc/self/fd", fd.Name())); name == src {
			t.Errorf("archive still open on descriptor %s", fd.Name())
		}
	}
}
