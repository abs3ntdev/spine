package epub

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPartialMD5(t *testing.T) {
	t.Run("tiny file (< 1024 bytes)", func(t *testing.T) {
		data := []byte("hello koreader partial md5 small buffer")
		p := filepath.Join(t.TempDir(), "tiny.bin")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}

		got, err := PartialMD5(p)
		if err != nil {
			t.Fatalf("PartialMD5 failed: %v", err)
		}

		wantSum := md5.Sum(data)
		want := hex.EncodeToString(wantSum[:])
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})

	t.Run("large buffer (> 64KB) exact offsets", func(t *testing.T) {
		// 100 KiB buffer: offsets hit are 0, 1024, 4096, 16384, 65536 (1024<<8 = 262144 is past EOF).
		size := 100 * 1024
		data := make([]byte, size)
		for i := range data {
			data[i] = byte((i*31 + 17) % 251)
		}
		p := filepath.Join(t.TempDir(), "large.bin")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}

		h := md5.New()
		offsets := []int{0, 1024, 4096, 16384, 65536}
		for _, off := range offsets {
			end := min(off+1024, len(data))
			h.Write(data[off:end])
		}
		want := hex.EncodeToString(h.Sum(nil))

		got, err := PartialMD5(p)
		if err != nil {
			t.Fatalf("PartialMD5 failed: %v", err)
		}
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})

	t.Run("buffer ending mid-chunk at offset 4096", func(t *testing.T) {
		// 4500 bytes: reads [0:1024], [1024:2048], [4096:4500] then stops.
		data := make([]byte, 4500)
		for i := range data {
			data[i] = byte(i % 256)
		}
		p := filepath.Join(t.TempDir(), "mid.bin")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}

		h := md5.New()
		h.Write(data[0:1024])
		h.Write(data[1024:2048])
		h.Write(data[4096:4500])
		want := hex.EncodeToString(h.Sum(nil))

		got, err := PartialMD5(p)
		if err != nil {
			t.Fatalf("PartialMD5 failed: %v", err)
		}
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})
}

func TestFilenameMD5AndFileSHA256(t *testing.T) {
	got := FilenameMD5("/some/nested/path/Dune.epub")
	wantSum := md5.Sum([]byte("Dune.epub"))
	if got != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("FilenameMD5 mismatch: got %s", got)
	}

	p := filepath.Join(t.TempDir(), "sha.bin")
	if err := os.WriteFile(p, []byte("spine-hash-test"), 0o644); err != nil {
		t.Fatal(err)
	}
	sha, err := FileSHA256(p)
	if err != nil {
		t.Fatalf("FileSHA256 failed: %v", err)
	}
	if len(sha) != 64 {
		t.Fatalf("expected 64-char sha256, got %q", sha)
	}
}

func TestSanitizeFilename(t *testing.T) {
	tests := []struct {
		name    string
		authors string
		title   string
		want    string
	}{
		{
			name:  "UTF-8 byte limit with room for library collision suffix",
			title: strings.Repeat("😀", 120),
			want:  strings.Repeat("😀", 59) + ".epub",
		},
		{
			name:    "invalid FAT32 chars in title",
			authors: "Frank Herbert",
			title:   "Dune: Messiah? / <Test>",
			want:    "Frank Herbert - Dune Messiah Test.epub",
		},
		{
			name:    "empty authors",
			authors: "",
			title:   "Dune: Messiah? / <Test>",
			want:    "Dune Messiah Test.epub",
		},
		{
			name:    "control chars and quotes and dots",
			authors: "  Ursula\tK. Le Guin... ",
			title:   "\"The Left Hand* | \\of\x00 Darkness\"...",
			want:    "Ursula K. Le Guin - The Left Hand of Darkness.epub",
		},
		{
			name:    "already has epub suffix",
			authors: "Author",
			title:   "My Book.EPUB",
			want:    "Author - My Book.epub",
		},
		{
			name:    "both empty",
			authors: "   ",
			title:   "???",
			want:    "book.epub",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeFilename(tc.authors, tc.title)
			if got != tc.want {
				t.Fatalf("SanitizeFilename(%q, %q) = %q, want %q", tc.authors, tc.title, got, tc.want)
			}
			if !strings.HasSuffix(got, ".epub") {
				t.Fatalf("expected .epub suffix: %q", got)
			}
			for _, bad := range []string{":", "?", "*", `"`, "<", ">", "|", "/", "\\"} {
				if strings.Contains(got, bad) {
					t.Fatalf("result %q contains forbidden char %q", got, bad)
				}
			}
		})
	}

	t.Run("long filename capped around 120 runes", func(t *testing.T) {
		longTitle := strings.Repeat("a", 200)
		got := SanitizeFilename("Author Name", longTitle)
		base := strings.TrimSuffix(got, ".epub")
		if len([]rune(base)) > maxBaseRunes {
			t.Fatalf("base length %d exceeds cap %d", len([]rune(base)), maxBaseRunes)
		}
		if !strings.HasSuffix(got, ".epub") {
			t.Fatalf("missing .epub suffix: %q", got)
		}
	})
}

func TestBakeMetadataAndParseRoundTrip(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.epub")
	dst := filepath.Join(dir, "dst.epub")

	origCover := makeTestPNG(t, 64, 64)
	origChapter := []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><img src="../images/cover.png"/></body></html>`)
	unrelated := makeTestJPEG(t, 32, 32)

	buildSyntheticEPUB(t, src, syntheticEPUBSpec{
		title:       "Old Title",
		authors:     []string{"Old Author"},
		description: "Old description",
		isbn:        "9780441172719",
		coverName:   "images/cover.png",
		coverMIME:   "image/png",
		coverData:   origCover,
		extraImages: map[string][]byte{"images/cover.jpg": unrelated, "spine-cover.jpg": unrelated},
		chapters: map[string][]byte{
			"text/ch1.xhtml": origChapter,
		},
	})

	newCover := makeTestJPEG(t, 120, 180)
	seriesIdx := 2.5
	target := Metadata{
		Title:       "Dune Messiah & Friends",
		Authors:     []string{"Frank Herbert", "Brian Herbert"},
		Description: "A gripping sequel on Arrakis.",
		SeriesName:  "Dune Chronicles",
		SeriesIndex: &seriesIdx,
		ISBN13:      "9780593098233",
		Language:    "en",
		Tags:        []string{"Science Fiction", "Space Opera"},
		CoverData:   newCover,
		CoverMIME:   "image/jpeg",
	}

	if err := BakeMetadata(src, dst, target); err != nil {
		t.Fatalf("BakeMetadata failed: %v", err)
	}

	// Verify mimetype is first and uncompressed (zip.Store) and chapter is untouched.
	zr, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatalf("open baked epub: %v", err)
	}
	defer zr.Close()

	if len(zr.File) == 0 || zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store {
		t.Fatalf("expected mimetype first with Store method, got %+v", zr.File[0])
	}
	gotChapter, err := readZipEntry(&zr.Reader, "OEBPS/text/ch1.xhtml")
	if err != nil {
		t.Fatalf("read chapter: %v", err)
	}
	if !bytes.Equal(gotChapter, origChapter) {
		t.Fatalf("chapter content altered during BakeMetadata")
	}
	for name, want := range map[string][]byte{
		"images/cover.png": origCover, "images/cover.jpg": unrelated, "spine-cover.jpg": unrelated,
	} {
		data, err := readZipEntry(&zr.Reader, "OEBPS/"+name)
		if err != nil || !bytes.Equal(data, want) {
			t.Errorf("lost or overwrote %s: %v", name, err)
		}
	}
	opf, err := readZipEntry(&zr.Reader, "OEBPS/content.opf")
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := parseOPF(opf, "OEBPS/content.opf")
	if err != nil {
		t.Fatal(err)
	}
	old := pkg.manifestByID["cover-img"]
	if old.Href != "images/cover.png" || old.MediaType != "image/png" || old.Properties != "" {
		t.Fatalf("original image should remain in the manifest without the cover marker: %+v", old)
	}
	if pkg.coverItem == nil || pkg.coverItem.ID != pkg.metaCoverRef || pkg.coverItem.Properties != "cover-image" {
		t.Fatalf("cover markers disagree: %s", opf)
	}

	// Parse back and assert every field matches.
	got, err := ParseMetadata(dst)
	if err != nil {
		t.Fatalf("ParseMetadata failed: %v", err)
	}

	if got.Title != target.Title {
		t.Errorf("Title = %q, want %q", got.Title, target.Title)
	}
	if got.ISBN13 != target.ISBN13 {
		t.Errorf("ISBN13 = %q, want %q", got.ISBN13, target.ISBN13)
	}
	if len(got.Authors) != len(target.Authors) || got.Authors[0] != target.Authors[0] || got.Authors[1] != target.Authors[1] {
		t.Errorf("Authors = %v, want %v", got.Authors, target.Authors)
	}
	if got.Description != target.Description {
		t.Errorf("Description = %q, want %q", got.Description, target.Description)
	}
	if got.SeriesName != target.SeriesName {
		t.Errorf("SeriesName = %q, want %q", got.SeriesName, target.SeriesName)
	}
	if got.SeriesIndex == nil || *got.SeriesIndex != *target.SeriesIndex {
		t.Errorf("SeriesIndex = %v, want %v", got.SeriesIndex, *target.SeriesIndex)
	}
	if got.Language != target.Language {
		t.Errorf("Language = %q, want %q", got.Language, target.Language)
	}
	if len(got.Tags) != len(target.Tags) || got.Tags[0] != target.Tags[0] || got.Tags[1] != target.Tags[1] {
		t.Errorf("Tags = %v, want %v", got.Tags, target.Tags)
	}
	if !bytes.Equal(got.CoverData, newCover) {
		t.Errorf("CoverData mismatch: got %d bytes, want %d bytes", len(got.CoverData), len(newCover))
	}
	if got.CoverMIME != "image/jpeg" {
		t.Errorf("CoverMIME = %q, want image/jpeg", got.CoverMIME)
	}

	t.Run("adds cover to EPUB without existing cover", func(t *testing.T) {
		noCoverSrc := filepath.Join(dir, "nocover.epub")
		noCoverDst := filepath.Join(dir, "withcover.epub")
		buildSyntheticEPUB(t, noCoverSrc, syntheticEPUBSpec{
			title:   "Coverless",
			authors: []string{"Someone"},
			isbn:    "9780441172719",
			chapters: map[string][]byte{
				"text/ch1.xhtml": origChapter,
			},
		})
		addedCover := makeTestPNG(t, 80, 100)
		if err := BakeMetadata(noCoverSrc, noCoverDst, Metadata{
			Title:     "Now Covered",
			CoverData: addedCover,
			CoverMIME: "image/png",
		}); err != nil {
			t.Fatalf("BakeMetadata failed: %v", err)
		}
		parsed, err := ParseMetadata(noCoverDst)
		if err != nil {
			t.Fatalf("ParseMetadata failed: %v", err)
		}
		if parsed.Title != "Now Covered" {
			t.Errorf("Title = %q, want Now Covered", parsed.Title)
		}
		if !bytes.Equal(parsed.CoverData, addedCover) || parsed.CoverMIME != "image/png" {
			t.Errorf("cover mismatch: len=%d mime=%q", len(parsed.CoverData), parsed.CoverMIME)
		}
	})
}

func TestOptimizeForPiccoPreservesXHTMLAndSpine(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.epub")
	dst := filepath.Join(dir, "picco.epub")

	bigJPEG := makeComplexColorJPEG(t, 1600, 1600)
	bigPNG := makeComplexColorPNG(t, 1600, 1600)

	ch1 := []byte(`<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>Ch1</title></head><body><p>Chapter 1 text with <img src="../images/cover.jpg" alt="cover"/></p></body></html>`)
	ch2 := []byte(`<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>Ch2</title></head><body><p>Chapter 2 text with <img src="../images/diagram.png" alt="diagram"/></p></body></html>`)

	buildSyntheticEPUB(t, src, syntheticEPUBSpec{
		title:     "Picco Test Book",
		authors:   []string{"Test Author"},
		coverName: "images/cover.jpg",
		coverMIME: "image/jpeg",
		coverData: bigJPEG,
		extraImages: map[string][]byte{
			"images/diagram.png": bigPNG,
		},
		chapters: map[string][]byte{
			"text/ch1.xhtml": ch1,
			"text/ch2.xhtml": ch2,
		},
	})

	if err := OptimizeForPicco(src, dst, 800); err != nil {
		t.Fatalf("OptimizeForPicco failed: %v", err)
	}

	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	dstInfo, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if dstInfo.Size() >= srcInfo.Size() {
		t.Fatalf("expected optimized EPUB (%d bytes) to be smaller than source (%d bytes)", dstInfo.Size(), srcInfo.Size())
	}

	srcZip, err := zip.OpenReader(src)
	if err != nil {
		t.Fatal(err)
	}
	defer srcZip.Close()

	dstZip, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer dstZip.Close()

	if len(srcZip.File) != len(dstZip.File) {
		t.Fatalf("entry count changed: src=%d dst=%d", len(srcZip.File), len(dstZip.File))
	}

	for i := range srcZip.File {
		sf := srcZip.File[i]
		df := dstZip.File[i]

		if sf.Name != df.Name {
			t.Fatalf("entry %d name/order changed: src=%q dst=%q", i, sf.Name, df.Name)
		}

		ext := strings.ToLower(filepath.Ext(sf.Name))
		if ext == ".jpg" || ext == ".jpeg" || ext == ".png" {
			data, err := readZipFile(df)
			if err != nil {
				t.Fatalf("read optimized image %q: %v", df.Name, err)
			}
			img, _, err := image.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("decode optimized image %q: %v", df.Name, err)
			}
			b := img.Bounds()
			if b.Dx() > 800 || b.Dy() > 800 {
				t.Fatalf("image %q dimensions %dx%d exceed 800", df.Name, b.Dx(), b.Dy())
			}
			continue
		}

		// Every non-image entry (especially .xhtml, .opf, container.xml, mimetype) MUST be byte-for-byte identical.
		srcBytes, err := readZipFile(sf)
		if err != nil {
			t.Fatal(err)
		}
		dstBytes, err := readZipFile(df)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(srcBytes, dstBytes) {
			t.Fatalf("non-image entry %q is NOT byte-for-byte identical after OptimizeForPicco", sf.Name)
		}
	}

	srcMD5, err := PartialMD5(src)
	if err != nil {
		t.Fatal(err)
	}
	dstMD5, err := PartialMD5(dst)
	if err != nil {
		t.Fatal(err)
	}
	if srcMD5 == dstMD5 {
		t.Fatalf("expected PartialMD5(src) != PartialMD5(dst), both were %s", srcMD5)
	}
}

func TestBakeAndPiccoHandleDeflatedDirectoryEntries(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "with-dir-entry.epub")
	base := filepath.Join(dir, "base.epub")

	buildSyntheticEPUB(t, base, syntheticEPUBSpec{
		title:   "Sunrise on the Reaping",
		authors: []string{"Suzanne Collins"},
	})

	// Repack base EPUB with an explicit deflated "META-INF/" directory entry
	// (2 raw deflate bytes for empty stream: 0x03 0x00), matching retail/Java/zip
	// packers that cause stdlib zip.Writer.Copy to fail with "zip: write to directory".
	zr, err := zip.OpenReader(base)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		if f.Name == "META-INF/container.xml" {
			rawDir, err := zw.CreateRaw(&zip.FileHeader{
				Name:               "META-INF_",
				Method:             zip.Deflate,
				CompressedSize64:   2,
				UncompressedSize64: 0,
			})
			if err != nil {
				t.Fatalf("create raw deflated dir entry: %v", err)
			}
			if _, err := rawDir.Write([]byte{0x03, 0x00}); err != nil {
				t.Fatalf("write raw deflated dir entry: %v", err)
			}
		}
		if err := zw.Copy(f); err != nil {
			t.Fatalf("copy %q: %v", f.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr.Close()
	patched := bytes.ReplaceAll(buf.Bytes(), []byte("META-INF_"), []byte("META-INF/"))
	if err := os.WriteFile(src, patched, 0o644); err != nil {
		t.Fatal(err)
	}

	baked := filepath.Join(dir, "baked.epub")
	if err := BakeMetadata(src, baked, Metadata{
		Title:   "Sunrise on the Reaping",
		Authors: []string{"Suzanne Collins"},
	}); err != nil {
		t.Fatalf("BakeMetadata failed on EPUB with deflated directory entry: %v", err)
	}

	picco := filepath.Join(dir, "picco.epub")
	if err := OptimizeForPicco(baked, picco, 800); err != nil {
		t.Fatalf("OptimizeForPicco failed on EPUB with directory entry: %v", err)
	}
}

type syntheticEPUBSpec struct {
	title       string
	authors     []string
	description string
	isbn        string
	coverName   string
	coverMIME   string
	coverData   []byte
	extraImages map[string][]byte
	chapters    map[string][]byte
}

func buildSyntheticEPUB(t *testing.T, outPath string, spec syntheticEPUBSpec) {
	t.Helper()
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)

	// 1. mimetype (stored first)
	if err := writeStoredBytes(zw, "mimetype", []byte("application/epub+zip")); err != nil {
		t.Fatal(err)
	}

	// 2. META-INF/container.xml
	containerXML := `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>`
	writeTestZipEntry(t, zw, "META-INF/container.xml", []byte(containerXML))

	// 3. Build OPF
	var metaBuf, manifestBuf, spineBuf strings.Builder
	metaBuf.WriteString("    <dc:identifier id=\"bookid\">urn:isbn:" + spec.isbn + "</dc:identifier>\n")
	metaBuf.WriteString("    <dc:title>" + escapeXMLText(spec.title) + "</dc:title>\n")
	for _, a := range spec.authors {
		metaBuf.WriteString("    <dc:creator>" + escapeXMLText(a) + "</dc:creator>\n")
	}
	if spec.description != "" {
		metaBuf.WriteString("    <dc:description>" + escapeXMLText(spec.description) + "</dc:description>\n")
	}
	metaBuf.WriteString("    <dc:language>en</dc:language>\n")
	if spec.coverName != "" {
		metaBuf.WriteString("    <meta name=\"cover\" content=\"cover-img\"/>\n")
		manifestBuf.WriteString("    <item id=\"cover-img\" href=\"" + spec.coverName + "\" media-type=\"" + spec.coverMIME + "\" properties=\"cover-image\"/>\n")
	}
	idx := 1
	for name := range spec.extraImages {
		mt := "image/png"
		if strings.HasSuffix(name, ".jpg") || strings.HasSuffix(name, ".jpeg") {
			mt = "image/jpeg"
		}
		manifestBuf.WriteString("    <item id=\"img" + string(rune('0'+idx)) + "\" href=\"" + name + "\" media-type=\"" + mt + "\"/>\n")
		idx++
	}
	chIdx := 1
	for name := range spec.chapters {
		id := "ch" + string(rune('0'+chIdx))
		manifestBuf.WriteString("    <item id=\"" + id + "\" href=\"" + name + "\" media-type=\"application/xhtml+xml\"/>\n")
		spineBuf.WriteString("    <itemref idref=\"" + id + "\"/>\n")
		chIdx++
	}

	opf := `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="bookid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
` + metaBuf.String() + `  </metadata>
  <manifest>
` + manifestBuf.String() + `  </manifest>
  <spine>
` + spineBuf.String() + `  </spine>
</package>`

	writeTestZipEntry(t, zw, "OEBPS/content.opf", []byte(opf))

	// Put images before chapters so PartialMD5 offsets cleanly overlap image payloads.
	if spec.coverName != "" && len(spec.coverData) > 0 {
		writeTestZipEntry(t, zw, "OEBPS/"+spec.coverName, spec.coverData)
	}
	for name, data := range spec.extraImages {
		writeTestZipEntry(t, zw, "OEBPS/"+name, data)
	}
	for name, data := range spec.chapters {
		writeTestZipEntry(t, zw, "OEBPS/"+name, data)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeTestZipEntry(t *testing.T, zw *zip.Writer, name string, data []byte) {
	t.Helper()
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(w, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8((x * 3) % 256), G: uint8((y * 5) % 256), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeComplexColorJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*7 + y*13 + (x^y)*3) % 256),
				G: uint8((x*11 + y*5 + (x&y)*9) % 256),
				B: uint8((x*17 + y*19) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeComplexColorPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*13 + y*7 + (x ^ y)) % 256),
				G: uint8((x*3 + y*29 + (x | y)) % 256),
				B: uint8((x*23 + y*11) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
