package epub

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// Runs are in visible order. para counts all <p>s in the chapter (even empty
// ones), not canonical blocks. Each anchor here starts at its own text run.
type syncRun struct {
	path, text       string
	para             int
	anchor           string
	start, paraStart int
}

type syncChapter struct {
	name, body   string
	runs         []syncRun
	base, length int
}

func TestSyncAccuracy(t *testing.T) {
	const pageSize = 512
	long := syncChapter{name: "long"}
	var body strings.Builder
	for n := 1; n <= 256; n++ {
		text := fmt.Sprintf("%d: ", n) + strings.Repeat("Across the river. ", 32)
		fmt.Fprintf(&body, "<p>%s</p>", text)
		long.runs = append(long.runs, syncRun{path: fmt.Sprintf("p[%d]/text()", n), text: text, para: n})
	}
	long.body = body.String()

	const heading = "Preface:"
	pagesOnly := strings.Repeat("x", 16*pageSize-len(heading))
	huge := strings.Repeat("An unbroken paragraph. ", 1024)
	const mixed = "漢字かな한글 e\u0301 😀🚀 𐐷 العربية שָׁלוֹם"
	const spaces = " \t  first\n\n   words  \t "
	chapters := []syncChapter{
		{name: "footnotes", body: `<p>Evidence<a id="ref" href="#note"><sup>[1]</sup></a> follows.</p>` +
			`<aside id="note"><p>Source text. <a href="#ref">Return</a></p></aside>`, runs: []syncRun{
			{path: "p/text()[1]", text: "Evidence", para: 1},
			{path: "p/a/sup/text()", text: "[1]", para: 1, anchor: "ref"},
			{path: "p/text()[2]", text: " follows.", para: 1},
			{path: "aside/p/text()", text: "Source text. ", para: 2, anchor: "note"},
			{path: "aside/p/a/text()", text: "Return", para: 2},
		}},
		{name: "inline", body: `<p>Before <em>one <strong>two</strong> three</em> after</p>`, runs: []syncRun{
			{path: "p/text()[1]", text: "Before ", para: 1},
			{path: "p/em/text()[1]", text: "one ", para: 1},
			{path: "p/em/strong/text()", text: "two", para: 1},
			{path: "p/em/text()[2]", text: " three", para: 1},
			{path: "p/text()[2]", text: " after", para: 1},
		}},
		{name: "unicode", body: `<p dir="rtl">` + mixed + `</p><p>終</p>`, runs: []syncRun{
			{path: "p[1]/text()", text: mixed, para: 1}, {path: "p[2]/text()", text: "終", para: 2},
		}},
		{name: "blocks", body: `<ul><li id="first">Item one</li><li><p>Item two</p></li></ul>` +
			`<table><tbody><tr><td><p>Cell</p></td></tr></tbody></table><blockquote><p>Quote</p></blockquote>`,
			runs: []syncRun{
				{path: "ul/li[1]/text()", text: "Item one", anchor: "first"},
				{path: "ul/li[2]/p/text()", text: "Item two", para: 1},
				{path: "table/tbody/tr/td/p/text()", text: "Cell", para: 2},
				{path: "blockquote/p/text()", text: "Quote", para: 3},
			}},
		{name: "images", body: `<p>A<img src="art.png" alt="art"/>B</p><p/><p><img src="art.png"/></p><p>End</p>`,
			runs: []syncRun{
				{path: "p[1]/text()[1]", text: "A", para: 1}, {path: "p[1]/text()[2]", text: "B", para: 1},
				{path: "p[4]/text()", text: "End", para: 4},
			}},
		{name: "whitespace", body: "<p>" + spaces + "<i>\n indented </i>\t   tail  \n</p>", runs: []syncRun{
			{path: "p/text()[1]", text: spaces, para: 1},
			{path: "p/i/text()", text: "\n indented ", para: 1},
			{path: "p/text()[2]", text: "\t   tail  \n", para: 1},
		}},
		{name: "no-p", body: "<h2>" + heading + "</h2><div>" + pagesOnly + "</div>", runs: []syncRun{
			{path: "h2/text()", text: heading}, {path: "div/text()", text: pagesOnly},
		}},
		{name: "single-p", body: "<p>" + huge + "</p>", runs: []syncRun{{path: "p/text()", text: huge, para: 1}}},
		long,
		{name: "short", body: "<p>!</p>", runs: []syncRun{{path: "p/text()", text: "!", para: 1}}},
	}

	// Count the fixture's text, including whitespace, without consulting either DOM.
	var total int
	for i := range chapters {
		c := &chapters[i]
		c.base = total
		var paraStart int
		for j, run := range c.runs {
			if j == 0 || run.para != c.runs[j-1].para {
				paraStart = c.length
			}
			c.runs[j].start, c.runs[j].paraStart = c.length, paraStart
			c.length += utf8.RuneCountInString(run.text)
		}
		total += c.length
	}
	standard, picco := syncBooks(t, chapters)
	for spine, c := range chapters {
		t.Run(c.name, func(t *testing.T) {
			exact, lossy := []float64{}, []float64{}
			pages := (c.length + pageSize - 1) / pageSize
			steps := min(96, c.length)
			samples := []int{1, c.length - 1}
			for i := range steps + 1 {
				samples = append(samples, i*c.length/steps)
			}
			slices.Sort(samples)
			for _, source := range slices.Compact(samples) {
				run := c.runAt(source)
				xp := fmt.Sprintf("/body/DocFragment[%d]/body/%s.%d", spine+1, run.path, source-run.start)
				check := func(stage string, got *CanonicalPosition, want int) {
					t.Helper()
					if got == nil {
						t.Fatalf("%s %s @%d -> nil, want %d (drift unknown)", stage, xp, source, want)
					}
					pct := float64(c.base+want) / float64(total)
					localOK := got.Spine == spine && got.CharOffset == want
					bookOK := got.BookCharOffset == c.base+want && got.TruePercentage == pct
					if !localOK || !bookOK {
						t.Fatalf("%s %s @%d -> %s spine=%d offset=%d book=%d pct=%g (drift %+d); "+
							"want spine=%d offset=%d book=%d pct=%g", stage, xp, source, got.XPath,
							got.Spine, got.CharOffset, got.BookCharOffset, got.TruePercentage, got.CharOffset-source,
							spine, want, c.base+want, pct)
					}
				}

				// KOSync resolves on standard but returns the original locator, not canon.XPath.
				incoming := ResolveXPointerPosition(standard, xp)
				check("push", incoming, source)
				check("canonical", ResolveXPointerPosition(standard, incoming.XPath), source)
				locator := xp
				var back *CanonicalPosition
				for range 2 {
					device := ResolveXPointerPosition(picco, locator)
					check("Picco", device, source)
					back = ResolveXPointerPosition(standard, device.XPath)
					check("standard", back, source)
					locator = back.XPath
				}
				exact = append(exact, math.Abs(float64(back.CharOffset-source)))

				// Without a locator require the exact anchor or paragraph start, not just
				// any position in the paragraph. The no-p chapter has equal 512-rune
				// pages, so even the page-only fallback has a known start (EOF on last).
				want := run.paraStart
				switch {
				case run.anchor != "":
					want = run.start
				case run.para == 0:
					want = min(source, c.length-1) / pageSize * pageSize
				}
				pos := incoming
				for _, stage := range []string{"CrossPoint", "repeat 1", "repeat 2"} {
					at := c.runAt(pos.CharOffset)
					var para *int
					if at.para > 0 {
						para = intPtr(at.para)
					}
					page := min(pos.CharOffset, c.length-1) / pageSize
					got := SynthesizeXPointerFromCrossPoint(standard, pos.Spine, at.anchor, para, page, pages)
					check(stage, got, want)
					pos = ResolveXPointerPosition(standard, got.XPath)
					check(stage+" canonical "+got.XPath, pos, want)
				}
				lossy = append(lossy, math.Abs(float64(pos.CharOffset-source)))
			}
			t.Logf("%-12s n=%3d |drift| runes (worst/median): exact=%s lossy=%s",
				c.name, len(lossy), syncDrift(exact), syncDrift(lossy))
		})
	}
}

func TestSyncPageBoundary(t *testing.T) {
	const pages = 30
	// Even and uneven page splits. Landing one rune early puts the reader on the
	// previous page, and each resend would then move back another page.
	for _, length := range []int{21000, 21001, 20987} {
		book, _ := syncBooks(t, []syncChapter{{name: "boundary", body: strings.Repeat("x", length)}})
		for page := range pages {
			pos := SynthesizeXPointerFromCrossPoint(book, 0, "", nil, page, pages)
			if pos == nil {
				t.Fatalf("length=%d page=%d: missing position", length, page)
			}
			first := pos.CharOffset == 0 || (pos.CharOffset-1)*pages/length < page
			if got := pos.CharOffset * pages / length; got != page || !first {
				t.Errorf("length=%d page=%d: offset=%d is on page %d (first rune: %t)",
					length, page, pos.CharOffset, got, first)
			}
		}
	}
}

// An image-heavy chapter can have more pages than characters. Its last page must
// not resolve to the end of the text, which would mark the book finished.
func TestSyncPageSparseChapter(t *testing.T) {
	const pages = 3
	book, _ := syncBooks(t, []syncChapter{{name: "sparse", body: `<p>A</p><img src="art.png"/><p>B</p>`}})
	for page, want := range []int{0, 1, 1} {
		pos := SynthesizeXPointerFromCrossPoint(book, 0, "", nil, page, pages)
		if pos == nil || pos.CharOffset != want || pos.TruePercentage >= 1 {
			t.Errorf("page %d of %d: got %+v, want offset %d", page, pages, pos, want)
		}
	}
}

func (c syncChapter) runAt(offset int) syncRun {
	for i := len(c.runs) - 1; i > 0; i-- {
		if offset >= c.runs[i].start {
			return c.runs[i]
		}
	}
	return c.runs[0]
}

func syncDrift(d []float64) string {
	slices.Sort(d)
	n := len(d)
	return fmt.Sprintf("%g/%g", d[n-1], (d[(n-1)/2]+d[n/2])/2)
}

func syncBooks(t *testing.T, chapters []syncChapter) (*BookDOM, *BookDOM) {
	t.Helper()
	files := map[string]string{
		"mimetype": "application/epub+zip",
		"META-INF/container.xml": `<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles>` +
			`<rootfile full-path="book.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"art.png": string(makeComplexColorPNG(t, 128, 96)),
	}
	var manifest, spine strings.Builder
	for _, c := range chapters {
		files[c.name+".xhtml"] = `<html xmlns="http://www.w3.org/1999/xhtml"><body>` + c.body + `</body></html>`
		fmt.Fprintf(&manifest, `<item id="%[1]s" href="%[1]s.xhtml" media-type="application/xhtml+xml"/>`, c.name)
		fmt.Fprintf(&spine, `<itemref idref="%s"/>`, c.name)
	}
	files["book.opf"] = `<package xmlns="http://www.idpf.org/2007/opf" version="3.0"><manifest>` + manifest.String() +
		`<item id="art" href="art.png" media-type="image/png"/></manifest><spine>` + spine.String() + `</spine></package>`
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "standard.epub"), filepath.Join(dir, "picco.epub")
	if err := os.WriteFile(src, buildZipBytes(t, files), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := OptimizeForPicco(src, dst, 32); err != nil {
		t.Fatal(err)
	}
	open := func(path string) *BookDOM {
		book, err := OpenBookDOM(path)
		if err != nil {
			t.Fatal(err)
		}
		return book
	}
	return open(src), open(dst)
}
