package epub

import (
	"archive/zip"
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	fixtureChapter0 = `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>t</title></head><body><p>Hello brave new world.</p><p>Second paragraph here.</p></body></html>`
	fixtureChapter1 = `<html xmlns="http://www.w3.org/1999/xhtml"><head><style>p{}</style></head><body><h1 id="c2">Two</h1>` + "\n" + `<p>Café 😀 <em>emphasis</em> tail text.</p></body></html>`
)

func buildZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if mt, ok := files["mimetype"]; ok {
		if err := writeStoredBytes(zw, "mimetype", []byte(mt)); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range files {
		if name == "mimetype" {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fixtureCrossOrbitEPUB builds the exact fixture EPUB from crossorbit/test/fixture.ts.
func fixtureCrossOrbitEPUB(t *testing.T) []byte {
	t.Helper()
	opf := `<?xml version="1.0"?><package version="3.0" unique-identifier="uid" xmlns="http://www.idpf.org/2007/opf">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">x</dc:identifier><dc:title>Fixture</dc:title></metadata>
<manifest><item id="c1" href="chapter.xhtml" media-type="application/xhtml+xml"/><item id="c2" href="text/two.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="c1"/><itemref idref="c2"/></spine></package>`
	return buildZipBytes(t, map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OPS/content.opf":        opf,
		"OPS/chapter.xhtml":      fixtureChapter0,
		"OPS/text/two.xhtml":     fixtureChapter1,
	})
}

func fixtureEPUBWithNav(t *testing.T) []byte {
	t.Helper()
	opf := `<?xml version="1.0"?><package version="3.0" unique-identifier="uid" xmlns="http://www.idpf.org/2007/opf">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">x</dc:identifier><dc:title>NavFixture</dc:title></metadata>
<manifest>
  <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
  <item id="c1" href="chapter.xhtml" media-type="application/xhtml+xml"/>
  <item id="c2" href="text/two.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="c1"/><itemref idref="c2"/></spine></package>`
	nav := `<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head><title>TOC</title></head>
<body>
  <nav epub:type="toc">
    <ol>
      <li><a href="chapter.xhtml">Chapter One: Brave World</a></li>
      <li><a href="text/two.xhtml#c2">Chapter Two: Café &amp; Emphasis</a></li>
    </ol>
  </nav>
</body>
</html>`
	return buildZipBytes(t, map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OPS/content.opf":        opf,
		"OPS/nav.xhtml":          nav,
		"OPS/chapter.xhtml":      fixtureChapter0,
		"OPS/text/two.xhtml":     fixtureChapter1,
	})
}

func fixtureEPUBWithNCX(t *testing.T) []byte {
	t.Helper()
	opf := `<?xml version="1.0"?><package version="2.0" unique-identifier="uid" xmlns="http://www.idpf.org/2007/opf">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">x</dc:identifier><dc:title>NCXFixture</dc:title></metadata>
<manifest>
  <item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>
  <item id="c1" href="chapter.xhtml" media-type="application/xhtml+xml"/>
  <item id="c2" href="text/two.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine toc="ncx"><itemref idref="c1"/><itemref idref="c2"/></spine></package>`
	ncx := `<?xml version="1.0" encoding="utf-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1">
  <navMap>
    <navPoint id="np1" playOrder="1">
      <navLabel><text>Prologue (NCX)</text></navLabel>
      <content src="chapter.xhtml"/>
      <navPoint id="np2" playOrder="2">
        <navLabel><text>Chapter 2 (NCX)</text></navLabel>
        <content src="text/two.xhtml#c2"/>
      </navPoint>
    </navPoint>
  </navMap>
</ncx>`
	return buildZipBytes(t, map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OPS/content.opf":        opf,
		"OPS/toc.ncx":            ncx,
		"OPS/chapter.xhtml":      fixtureChapter0,
		"OPS/text/two.xhtml":     fixtureChapter1,
	})
}

func intPtr(v int) *int { return &v }

func TestCrossOrbitXPointerParity(t *testing.T) {
	book, err := OpenBookDOMBytes(fixtureCrossOrbitEPUB(t))
	if err != nil {
		t.Fatalf("OpenBookDOMBytes failed: %v", err)
	}

	pXP := func(n, offset int) string {
		return fmt.Sprintf("/body/DocFragment[1]/body/p[%d]/text().%d", n, offset)
	}

	t.Run("reads the spine and parses xpointers", func(t *testing.T) {
		wantSpine := []string{"OPS/chapter.xhtml", "OPS/text/two.xhtml"}
		if len(book.Spine) != len(wantSpine) || book.Spine[0] != wantSpine[0] || book.Spine[1] != wantSpine[1] {
			t.Fatalf("Spine = %v, want %v", book.Spine, wantSpine)
		}

		parsed := ParseXPointer("/body/DocFragment[2]/body/p/text()[1].6")
		if parsed == nil {
			t.Fatal("expected parsed xpointer, got nil")
		}
		if parsed.Spine != 1 {
			t.Errorf("Spine = %d, want 1", parsed.Spine)
		}
		if parsed.TextIndex == nil || *parsed.TextIndex != 1 {
			t.Errorf("TextIndex = %v, want 1", parsed.TextIndex)
		}
		if parsed.Offset == nil || *parsed.Offset != 6 {
			t.Errorf("Offset = %v, want 6", parsed.Offset)
		}
		if len(parsed.Steps) != 2 || parsed.Steps[0] != (XPathStep{Name: "body", Index: 1}) || parsed.Steps[1] != (XPathStep{Name: "p", Index: 1}) {
			t.Errorf("Steps = %+v, want [body:1 p:1]", parsed.Steps)
		}

		if got := ParseXPointer("epubcfi(/6/2)"); got != nil {
			t.Errorf("expected nil for epubcfi, got %+v", got)
		}
	})

	t.Run("maps device offsets to text ranges", func(t *testing.T) {
		r1 := ClippingToXPointers(book, 0, "brave new", intPtr(6), intPtr(15))
		if r1 == nil || r1.Pos0 != pXP(1, 6) || r1.Pos1 != pXP(1, 15) {
			t.Fatalf("r1 = %+v, want {%s, %s}", r1, pXP(1, 6), pXP(1, 15))
		}

		r2 := ClippingToXPointers(book, 0, "Second paragraph", intPtr(22), intPtr(38))
		if r2 == nil || r2.Pos0 != pXP(2, 0) || r2.Pos1 != pXP(2, 16) {
			t.Fatalf("r2 = %+v, want {%s, %s}", r2, pXP(2, 0), pXP(2, 16))
		}
	})

	t.Run("maps a BookOrbit range back to device offsets", func(t *testing.T) {
		got := XPointersToOffsets(book, pXP(2, 7), pXP(2, 16), "paragraph")
		if got == nil {
			t.Fatal("expected ClippingOffsets, got nil")
		}
		if got.Spine != 0 || got.Start != 29 || got.End != 38 || got.Text != "paragraph" {
			t.Fatalf("got = %+v, want spine=0 start=29 end=38 text=paragraph", got)
		}
		if got.Para == nil || *got.Para != 1 {
			t.Errorf("Para = %v, want 1", got.Para)
		}

		if bad := XPointersToOffsets(book, "/body/DocFragment[1]/body/div[9]/text().0", "", "x"); bad != nil {
			t.Fatalf("expected nil for unmatched range and quote, got %+v", bad)
		}
	})

	t.Run("falls back to quote search when offsets disagree", func(t *testing.T) {
		r := ClippingToXPointers(book, 0, "brave  new", intPtr(0), intPtr(5))
		if r == nil || r.Pos0 != pXP(1, 6) || r.Pos1 != pXP(1, 15) {
			t.Fatalf("r = %+v, want {%s, %s}", r, pXP(1, 6), pXP(1, 15))
		}
		if got := ClippingToXPointers(book, 0, "absent", nil, nil); got != nil {
			t.Fatalf("expected nil for absent quote, got %+v", got)
		}
		if got := ClippingToXPointers(book, 0, "ra", nil, nil); got != nil {
			t.Fatalf("expected nil for ambiguous quote 'ra', got %+v", got)
		}
	})

	t.Run("round-trips across elements and astral characters in code points", func(t *testing.T) {
		quote := "😀 emphasis tail"
		rng := ClippingToXPointers(book, 1, quote, nil, nil)
		if rng == nil {
			t.Fatal("expected non-nil XPointerRange")
		}
		wantPos0 := "/body/DocFragment[2]/body/p/text()[1].5"
		wantPos1 := "/body/DocFragment[2]/body/p/text()[2].5"
		if rng.Pos0 != wantPos0 {
			t.Errorf("Pos0 = %q, want %q", rng.Pos0, wantPos0)
		}
		if rng.Pos1 != wantPos1 {
			t.Errorf("Pos1 = %q, want %q", rng.Pos1, wantPos1)
		}

		back := XPointersToOffsets(book, rng.Pos0, rng.Pos1, "")
		if back == nil {
			t.Fatal("expected non-nil ClippingOffsets")
		}
		if back.Text != quote {
			t.Errorf("Text = %q, want %q", back.Text, quote)
		}
		wantStart := utf8.RuneCountInString("Two\nCafé ")
		if back.Start != wantStart {
			t.Errorf("Start = %d, want %d", back.Start, wantStart)
		}
		if back.Para == nil || *back.Para != 1 {
			t.Errorf("Para = %v, want 1", back.Para)
		}

		again := ClippingToXPointers(book, 1, back.Text, intPtr(back.Start), intPtr(back.End))
		if again == nil || *again != *rng {
			t.Fatalf("round-trip mismatch: got %+v, want %+v", again, rng)
		}
	})
}

func TestTOCAndNonVisibleElements(t *testing.T) {
	t.Run("EPUB3 nav.xhtml TOC", func(t *testing.T) {
		book, err := OpenBookDOMBytes(fixtureEPUBWithNav(t))
		if err != nil {
			t.Fatalf("OpenBookDOMBytes failed: %v", err)
		}
		if got := book.ChapterTitle(0); got != "Chapter One: Brave World" {
			t.Errorf("ChapterTitle(0) = %q, want %q", got, "Chapter One: Brave World")
		}
		if got := book.ChapterTitle(1); got != "Chapter Two: Café & Emphasis" {
			t.Errorf("ChapterTitle(1) = %q, want %q", got, "Chapter Two: Café & Emphasis")
		}
		if got := book.ChapterTitle(99); got != "" {
			t.Errorf("ChapterTitle(99) = %q, want empty", got)
		}

		// Verify XPointersToOffsets populates Chapter from TOC.
		off := XPointersToOffsets(book, "/body/DocFragment[2]/body/p/text()[1].5", "/body/DocFragment[2]/body/p/text()[2].5", "")
		if off == nil {
			t.Fatal("expected offsets")
		}
		if off.Chapter != "Chapter Two: Café & Emphasis" {
			t.Errorf("Chapter = %q, want %q", off.Chapter, "Chapter Two: Café & Emphasis")
		}
	})

	t.Run("EPUB2 toc.ncx TOC", func(t *testing.T) {
		book, err := OpenBookDOMBytes(fixtureEPUBWithNCX(t))
		if err != nil {
			t.Fatalf("OpenBookDOMBytes failed: %v", err)
		}
		if got := book.ChapterTitle(0); got != "Prologue (NCX)" {
			t.Errorf("ChapterTitle(0) = %q, want %q", got, "Prologue (NCX)")
		}
		if got := book.ChapterTitle(1); got != "Chapter 2 (NCX)" {
			t.Errorf("ChapterTitle(1) = %q, want %q", got, "Chapter 2 (NCX)")
		}
	})

	t.Run("VisibleTextMap ignores head/style/script/title/rp", func(t *testing.T) {
		xhtml := `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>Ignored Title</title><style>.a{color:red}</style></head><body><script>var x=1;</script><style>p{}</style><p>Hello <ruby>漢<rp>(</rp><rt>かん</rt><rp>)</rp></ruby>!</p></body></html>`
		root := parseChapterHTML([]byte(xhtml))
		vmap := NewVisibleTextMap(root)
		got := vmap.Text(0, vmap.Length)
		want := "Hello 漢かん!"
		if got != want {
			t.Fatalf("VisibleText = %q (len=%d), want %q (len=%d)", got, vmap.Length, want, utf8.RuneCountInString(want))
		}
	})
}

func TestResolveXPointerPosition(t *testing.T) {
	book, err := OpenBookDOMBytes(fixtureEPUBWithNav(t))
	if err != nil {
		t.Fatalf("OpenBookDOMBytes failed: %v", err)
	}

	// Chapter 0: "Hello brave new world." (22) + "Second paragraph here." (22) = 44 runes
	// Chapter 1: "Two\nCafé 😀 emphasis tail text." = 30 runes
	wantCh0Len := utf8.RuneCountInString("Hello brave new world.Second paragraph here.")
	wantCh1Len := utf8.RuneCountInString("Two\nCafé 😀 emphasis tail text.")
	if book.SpineLengths[0] != wantCh0Len || book.SpineLengths[1] != wantCh1Len {
		t.Fatalf("SpineLengths = %v, want [%d %d]", book.SpineLengths, wantCh0Len, wantCh1Len)
	}
	if book.TotalChars != wantCh0Len+wantCh1Len {
		t.Fatalf("TotalChars = %d, want %d", book.TotalChars, wantCh0Len+wantCh1Len)
	}

	t.Run("exact text node xpointer in chapter 2", func(t *testing.T) {
		pos := ResolveXPointerPosition(book, "/body/DocFragment[2]/body/p/text()[1].5")
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		wantCharOff := utf8.RuneCountInString("Two\nCafé ")
		wantBookOff := wantCh0Len + wantCharOff
		wantPct := float64(wantBookOff) / float64(book.TotalChars)

		if pos.Spine != 1 {
			t.Errorf("Spine = %d, want 1", pos.Spine)
		}
		if pos.CharOffset != wantCharOff {
			t.Errorf("CharOffset = %d, want %d", pos.CharOffset, wantCharOff)
		}
		if pos.BookCharOffset != wantBookOff {
			t.Errorf("BookCharOffset = %d, want %d", pos.BookCharOffset, wantBookOff)
		}
		if math.Abs(pos.TruePercentage-wantPct) > 1e-9 {
			t.Errorf("TruePercentage = %.9f, want %.9f", pos.TruePercentage, wantPct)
		}
		if pos.XPath != "/body/DocFragment[2]/body/p/text()[1].5" {
			t.Errorf("XPath = %q, want %q", pos.XPath, "/body/DocFragment[2]/body/p/text()[1].5")
		}
		if pos.ChapterTitle != "Chapter Two: Café & Emphasis" {
			t.Errorf("ChapterTitle = %q, want %q", pos.ChapterTitle, "Chapter Two: Café & Emphasis")
		}
		if pos.ContextSnippet != "Two Café 😀 emphasis tail text." {
			t.Errorf("ContextSnippet = %q, want %q", pos.ContextSnippet, "Two Café 😀 emphasis tail text.")
		}
		if pos.Para == nil || *pos.Para != 1 {
			t.Errorf("Para = %v, want 1", pos.Para)
		}
	})

	t.Run("element-only xpointer without text().N resolves to first text node", func(t *testing.T) {
		pos := ResolveXPointerPosition(book, "/body/DocFragment[1]/body/p[2]")
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		if pos.Spine != 0 {
			t.Errorf("Spine = %d, want 0", pos.Spine)
		}
		if pos.CharOffset != 22 {
			t.Errorf("CharOffset = %d, want 22", pos.CharOffset)
		}
		if pos.BookCharOffset != 22 {
			t.Errorf("BookCharOffset = %d, want 22", pos.BookCharOffset)
		}
		if pos.XPath != "/body/DocFragment[1]/body/p[2]/text().0" {
			t.Errorf("XPath = %q, want /body/DocFragment[1]/body/p[2]/text().0", pos.XPath)
		}
		if pos.ChapterTitle != "Chapter One: Brave World" {
			t.Errorf("ChapterTitle = %q, want Chapter One: Brave World", pos.ChapterTitle)
		}
		if pos.Para == nil || *pos.Para != 1 {
			t.Errorf("Para = %v, want 1", pos.Para)
		}
	})

	t.Run("invalid xpointer returns nil", func(t *testing.T) {
		if pos := ResolveXPointerPosition(book, "/body/DocFragment[99]/body/p/text().0"); pos != nil {
			t.Errorf("expected nil for out-of-range spine, got %+v", pos)
		}
		if pos := ResolveXPointerPosition(book, "not-an-xpointer"); pos != nil {
			t.Errorf("expected nil for malformed xpointer, got %+v", pos)
		}
	})
}

func TestCrossPointParagraphStart(t *testing.T) {
	const chapter = `<html xmlns="http://www.w3.org/1999/xhtml"><body>` +
		`<p><em>First</em> second</p><p><span><b>Only</b></span></p>` +
		"<p>\n<em>Next</em><a id=\"empty\"/> tail</p></body></html>"
	file := filepath.Join(t.TempDir(), "inline.epub")
	buildSyntheticEPUB(t, file, syntheticEPUBSpec{
		chapters: map[string][]byte{"inline.xhtml": []byte(chapter)},
	})
	book, err := OpenBookDOM(file)
	if err != nil {
		t.Fatal(err)
	}

	const base = "/body/DocFragment[1]/body/"
	for _, tc := range []struct {
		path string
		want int
	}{
		{path: "p[1].0", want: 0},
		{path: "p[1]/text()[1].0", want: 5},
		{path: "p[1].2", want: 7},
		{path: "p[2].0", want: 12},
		// The newline is indexed as text()[1], but isn't the paragraph anchor.
		{path: "p[3].0", want: 17},
		{path: "p[3]/text()[2].0", want: 21},
	} {
		pos := ResolveXPointerPosition(book, base+tc.path)
		if pos == nil || pos.CharOffset != tc.want {
			t.Errorf("%s: got %+v, want offset %d", tc.path, pos, tc.want)
			continue
		}
		if back := ResolveXPointerPosition(book, pos.XPath); back == nil || back.CharOffset != tc.want {
			t.Errorf("%s: canonical path %s resolved to %+v", tc.path, pos.XPath, back)
		}
	}
	if pos := ResolveXPointerPosition(book, base+"p[2]/text()[1].0"); pos != nil {
		t.Errorf("explicit missing direct text resolved to %+v", pos)
	}

	clip := XPointersToOffsets(
		book,
		base+"p[1].0",
		base+"p[1]/text()[1].0",
		"",
	)
	if clip == nil || clip.Text != "First" || clip.Para == nil || *clip.Para != 0 {
		t.Errorf("expected first inline word in clipping block 0, got %+v", clip)
	}
}

func TestSynthesizeXPointerFromCrossPoint(t *testing.T) {
	richChapter := `<?xml version="1.0" encoding="utf-8"?>
<html xmlns="http://www.w3.org/1999/xhtml">
<head><title/></head>
<body>
  <a id="empty-top"/>
  <h1 id="heading-1">Chapter Heading</h1>
  <div>
    <p>Paragraph one with some opening prose.</p>
    <p id="target-p">Paragraph two is the anchor target.</p>
  </div>
  <div>Leaf div block content here.</div>
  <blockquote>Quoted wisdom from afar.</blockquote>
  <ul><li>List item alpha.</li><li>List item beta.</li></ul>
  <section><p><em>Third</em> paragraph.</p></section>
</body>
</html>`
	opf := `<?xml version="1.0"?><package version="3.0" unique-identifier="uid" xmlns="http://www.idpf.org/2007/opf">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="uid">x</dc:identifier><dc:title>Rich</dc:title></metadata>
<manifest>
  <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
  <item id="c1" href="rich.xhtml" media-type="application/xhtml+xml"/>
</manifest>
<spine><itemref idref="c1"/></spine></package>`
	nav := `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><body><nav epub:type="toc"><ol><li><a href="rich.xhtml">Rich Chapter</a></li></ol></nav></body></html>`

	book, err := OpenBookDOMBytes(buildZipBytes(t, map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OPS/content.opf":        opf,
		"OPS/nav.xhtml":          nav,
		"OPS/rich.xhtml":         richChapter,
	}))
	if err != nil {
		t.Fatalf("OpenBookDOMBytes failed: %v", err)
	}

	t.Run("priority 1: anchor with text", func(t *testing.T) {
		pos := SynthesizeXPointerFromCrossPoint(book, 0, "target-p", intPtr(0), 1, 10)
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		if pos.XPath != "/body/DocFragment[1]/body/div[1]/p[2]/text().0" {
			t.Errorf("XPath = %q, want /body/DocFragment[1]/body/div[1]/p[2]/text().0", pos.XPath)
		}
		if pos.Para == nil || *pos.Para != 2 {
			t.Errorf("Para = %v, want 2", pos.Para)
		}
		// Must round-trip through ResolveXPointerPosition.
		resolved := ResolveXPointerPosition(book, pos.XPath)
		if resolved == nil || resolved.CharOffset != pos.CharOffset {
			t.Fatalf("round-trip failed: resolved=%+v, pos=%+v", resolved, pos)
		}
	})

	t.Run("priority 1: self-closing empty anchor resolves to following heading", func(t *testing.T) {
		pos := SynthesizeXPointerFromCrossPoint(book, 0, "empty-top", nil, 0, 0)
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		if pos.XPath != "/body/DocFragment[1]/body/h1/text().0" {
			t.Errorf("XPath = %q, want /body/DocFragment[1]/body/h1/text().0", pos.XPath)
		}
		if pos.Para == nil || *pos.Para != 0 {
			t.Errorf("Para = %v, want 0", pos.Para)
		}
	})

	t.Run("priority 2: one-based p count, legacy zero selects first block", func(t *testing.T) {
		cases := []struct {
			para      int
			wantBlock int
			wantXPath string
		}{
			{para: 0, wantBlock: 0, wantXPath: "/body/DocFragment[1]/body/h1/text().0"},
			{para: 1, wantBlock: 1, wantXPath: "/body/DocFragment[1]/body/div[1]/p[1]/text().0"},
			{para: 2, wantBlock: 2, wantXPath: "/body/DocFragment[1]/body/div[1]/p[2]/text().0"},
			{para: 3, wantBlock: 7, wantXPath: "/body/DocFragment[1]/body/section/p/em/text().0"},
		}
		for _, tc := range cases {
			pos := SynthesizeXPointerFromCrossPoint(book, 0, "", intPtr(tc.para), 0, 0)
			if pos == nil {
				t.Fatalf("para=%d: got nil", tc.para)
			}
			if pos.XPath != tc.wantXPath {
				t.Errorf("para=%d: XPath = %q, want %q", tc.para, pos.XPath, tc.wantXPath)
			}
			if pos.Para == nil || *pos.Para != tc.wantBlock {
				t.Errorf("para=%d: wrong canonical block, want %d", tc.para, tc.wantBlock)
			}
			resolved := ResolveXPointerPosition(book, pos.XPath)
			if resolved == nil || resolved.CharOffset != pos.CharOffset {
				t.Errorf("para=%d: round-trip mismatch: resolved=%+v pos=%+v", tc.para, resolved, pos)
			}
		}
	})

	t.Run("priority 3: page/pages interpolation", func(t *testing.T) {
		// No fourth p, even though the chapter has more than four blocks.
		pos := SynthesizeXPointerFromCrossPoint(book, 0, "", intPtr(4), 5, 10)
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		wantChar := (book.SpineLengths[0] + 1) / 2 // first character of the second half
		if pos.CharOffset != wantChar {
			t.Errorf("CharOffset = %d, want %d", pos.CharOffset, wantChar)
		}
		resolved := ResolveXPointerPosition(book, pos.XPath)
		if resolved == nil || resolved.CharOffset != pos.CharOffset {
			t.Fatalf("interpolated XPath %q failed to round-trip: resolved=%+v", pos.XPath, resolved)
		}
	})

	t.Run("priority 4: fallback to start of chapter", func(t *testing.T) {
		pos := SynthesizeXPointerFromCrossPoint(book, 0, "missing-anchor", intPtr(999), 0, 0)
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		if pos.CharOffset != 0 {
			t.Errorf("CharOffset = %d, want 0", pos.CharOffset)
		}
		if pos.XPath == "" || ParseXPointer(pos.XPath) == nil {
			t.Errorf("expected valid XPath, got %q", pos.XPath)
		}
	})
}

func TestFindSnippetPosition(t *testing.T) {
	book, err := OpenBookDOMBytes(fixtureEPUBWithNav(t))
	if err != nil {
		t.Fatalf("OpenBookDOMBytes failed: %v", err)
	}

	t.Run("finds unique snippet in chapter 0", func(t *testing.T) {
		pos := FindSnippetPosition(book, "Second   paragraph here.")
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		if pos.Spine != 0 || pos.CharOffset != 22 {
			t.Errorf("got spine=%d offset=%d, want spine=0 offset=22", pos.Spine, pos.CharOffset)
		}
		if pos.XPath != "/body/DocFragment[1]/body/p[2]/text().0" {
			t.Errorf("XPath = %q, want /body/DocFragment[1]/body/p[2]/text().0", pos.XPath)
		}
		if pos.ChapterTitle != "Chapter One: Brave World" {
			t.Errorf("ChapterTitle = %q, want Chapter One: Brave World", pos.ChapterTitle)
		}
	})

	t.Run("finds unique snippet across inline elements and emoji in chapter 1", func(t *testing.T) {
		pos := FindSnippetPosition(book, "😀 emphasis tail")
		if pos == nil {
			t.Fatal("expected CanonicalPosition, got nil")
		}
		if pos.Spine != 1 {
			t.Errorf("Spine = %d, want 1", pos.Spine)
		}
		if pos.XPath != "/body/DocFragment[2]/body/p/text()[1].5" {
			t.Errorf("XPath = %q, want /body/DocFragment[2]/body/p/text()[1].5", pos.XPath)
		}
		if pos.ChapterTitle != "Chapter Two: Café & Emphasis" {
			t.Errorf("ChapterTitle = %q, want Chapter Two: Café & Emphasis", pos.ChapterTitle)
		}
	})

	t.Run("returns nil when snippet is absent or ambiguous across chapters", func(t *testing.T) {
		if pos := FindSnippetPosition(book, "nonexistent text"); pos != nil {
			t.Errorf("expected nil for absent snippet, got %+v", pos)
		}
		// "." appears in both chapter 0 (twice) and chapter 1 (once); "e" appears multiple times.
		if pos := FindSnippetPosition(book, "."); pos != nil {
			t.Errorf("matched once in one chapter but twice in another: %+v", pos)
		}
		if pos := FindSnippetPosition(book, "e"); pos != nil {
			t.Errorf("expected nil for ambiguous snippet, got %+v", pos)
		}
	})
}

func TestReanchorProgress(t *testing.T) {
	const text = "  Café 😀   green\t\tfields by the river. A fox jumps across a log and runs into the forest. The end.  "
	book := func(body string) *BookDOM {
		t.Helper()
		file := filepath.Join(t.TempDir(), "edition.epub")
		buildSyntheticEPUB(t, file, syntheticEPUBSpec{
			chapters: map[string][]byte{"one.xhtml": []byte("<html><body>" + body + "</body></html>")},
		})
		dom, err := OpenBookDOM(file)
		if err != nil {
			t.Fatal(err)
		}
		return dom
	}
	original := book("<p>" + text + "</p>")
	identical := book("<p>" + text + "</p>")
	shifted := book("<p>新😀!</p><p>" + text + "</p>")
	for offset := 0; offset <= utf8.RuneCountInString(text); offset++ {
		xp := fmt.Sprintf("/body/DocFragment[1]/body/p/text().%d", offset)
		old := ResolveXPointerPosition(original, xp)
		anchor := ProgressAnchor{Locator: xp, Snippet: old.ContextSnippet}
		got := ReanchorProgress(original, identical, anchor)
		if got == nil || got.XPath != xp || got.CharOffset != offset || got.TruePercentage != old.TruePercentage {
			t.Fatalf("identical edition at %d: %+v", offset, got)
		}
		got = ReanchorProgress(original, shifted, anchor)
		if got == nil || got.CharOffset != offset+3 {
			t.Fatalf("shifted edition at %d: %+v", offset, got)
		}
		roundTrip := ResolveXPointerPosition(shifted, got.XPath)
		if roundTrip == nil || roundTrip.CharOffset != offset+3 {
			t.Fatalf("invalid reanchored locator %s: %+v", got.XPath, roundTrip)
		}
	}

	// The same locator still resolves in this short chapter, but its text moved.
	short := book("<p>Café   😀 tail</p>")
	changed := book("<p>Café 😀 tail</p>")
	anchor := ProgressAnchor{Locator: "/body/DocFragment[1]/body/p/text().9", Snippet: "Café 😀 tail"}
	if got := ReanchorProgress(short, changed, anchor); got == nil || got.CharOffset != 7 {
		t.Fatalf("collapsed whitespace: %+v", got)
	}
	anchor = ProgressAnchor{Spine: intPtr(0), CharOffset: intPtr(9), Snippet: "Café 😀 tail"}
	if got := ReanchorProgress(short, changed, anchor); got == nil || got.CharOffset != 7 {
		t.Fatalf("canonical offsets without a locator: %+v", got)
	}
	if got := ReanchorProgress(nil, shifted, anchor); got != nil {
		t.Fatalf("unverified coordinates matched unrelated text: %+v", got)
	}
	moved := book("<p>Preface</p><p>Café 😀 tail</p>")
	if got := ReanchorProgress(nil, moved, anchor); got != nil {
		t.Fatalf("missing source should not reset known progress to the snippet start: %+v", got)
	}
	if got := ReanchorProgress(nil, changed, ProgressAnchor{Snippet: "😀  tail"}); got == nil || got.CharOffset != 5 {
		t.Fatalf("legacy text-only snippet: %+v", got)
	}
	repeated := book("<p>" + strings.Repeat("word ", 50) + "</p>")
	pos := ResolveXPointerPosition(repeated, "/body/DocFragment[1]/body/p/text().115")
	anchor = ProgressAnchor{Locator: pos.XPath, Snippet: pos.ContextSnippet}
	if got := ReanchorProgress(repeated, repeated, anchor); got == nil || got.CharOffset != 115 {
		t.Fatalf("verified locator lost in repeated text: %+v", got)
	}

	// An insertion inside the context invalidates the full snippet, but not
	// the text containing the cursor. A repeated paragraph is not evidence.
	const para = "The bridge crossed a wide river."
	original = book("<h1>Title</h1><p>" + para + "</p>")
	shifted = book("<h1>Title</h1><p>New 😀</p><p>" + para + "</p>")
	duplicate := book("<p>" + para + "</p><p>" + para + "</p>")
	for _, off := range []int{0, 15, len(para)} {
		xp := fmt.Sprintf("/body/DocFragment[1]/body/p/text().%d", off)
		anchor = ProgressAnchor{Locator: xp, Snippet: "Title" + para, Spine: intPtr(0), CharOffset: intPtr(2)}
		if got := ReanchorProgress(original, shifted, anchor); got == nil || got.CharOffset != 10+off {
			t.Fatalf("inserted paragraph at offset %d: %+v", off, got)
		}
		if got := ReanchorProgress(original, duplicate, anchor); got != nil {
			t.Fatalf("accepted ambiguous paragraph: %+v", got)
		}
	}
}

func TestReanchorAnnotation(t *testing.T) {
	book, err := OpenBookDOMBytes(fixtureEPUBWithNav(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, quote := range []string{".", "a", " ", "absent"} {
		if got := ReanchorAnnotation(book, XPointerRange{}, quote); got != nil {
			t.Errorf("unverified quote %q matched %+v", quote, got)
		}
	}
	loc := XPointerRange{Pos0: "/body/DocFragment[1]/body/p[2]/text().21", Pos1: "/body/DocFragment[1]/body/p[2]/text().22"}
	if got := ReanchorAnnotation(book, loc, "."); got == nil || *got != loc {
		t.Errorf("verified range lost: %+v", got)
	}
	got := ReanchorAnnotation(book, loc, "😀 emphasis")
	if got == nil || got.Pos0 != "/body/DocFragment[2]/body/p/text()[1].5" {
		t.Fatalf("unique moved quote: %+v", got)
	}
}

func TestDOMCacheReloadsOnFileChangeAndConcurrentSafe(t *testing.T) {
	dir := t.TempDir()
	epubPath := filepath.Join(dir, "book.epub")
	if err := os.WriteFile(epubPath, fixtureCrossOrbitEPUB(t), 0o644); err != nil {
		t.Fatal(err)
	}

	cache := NewDOMCache(8)

	b1, err := cache.Get(epubPath)
	if err != nil {
		t.Fatalf("first Get failed: %v", err)
	}
	b2, err := cache.Get(epubPath)
	if err != nil {
		t.Fatalf("second Get failed: %v", err)
	}
	if b1 != b2 {
		t.Fatalf("expected cache hit to return identical *BookDOM pointer")
	}

	// Concurrent Chapter() and Get() access under -race.
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := cache.Get(epubPath)
			if err != nil {
				t.Errorf("concurrent Get failed: %v", err)
				return
			}
			if b.Chapter(0) == nil || b.Chapter(1) == nil {
				t.Errorf("concurrent Chapter returned nil")
			}
		}()
	}
	wg.Wait()

	// Replace the EPUB with updated content (with NAV TOC) and advance mtime to verify invalidation.
	if err := os.WriteFile(epubPath, fixtureEPUBWithNav(t), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(epubPath, future, future); err != nil {
		t.Fatal(err)
	}

	b3, err := cache.Get(epubPath)
	if err != nil {
		t.Fatalf("Get after replace failed: %v", err)
	}
	if b3 == b1 {
		t.Fatalf("expected replaced EPUB to reload new *BookDOM")
	}
	if got := b3.ChapterTitle(0); got != "Chapter One: Brave World" {
		t.Errorf("reloaded book ChapterTitle(0) = %q, want Chapter One: Brave World", got)
	}
}
