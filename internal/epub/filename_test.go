package epub

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPiccoFilename(t *testing.T) {
	if got := PiccoFilename("Book.EPUB", 1); got != "Book.epub" {
		t.Errorf("firmware normalizes the extension, got %q", got)
	}
	boundary := strings.Repeat("😀", 25) + ".epub"
	if got := PiccoFilename(boundary, 1); got != boundary {
		t.Errorf("100-byte stem should fit before .epub, got %q", got)
	}
	// The original disambiguator can lie entirely past the firmware cutoff.
	base := strings.Repeat("海", 50)
	seen := make(map[string]bool)
	for _, name := range []string{base + ".epub", base + " (2).epub"} {
		for _, attempt := range []int{1, 2, 100} {
			got := PiccoFilename(name, attempt)
			stem, ok := strings.CutSuffix(got, ".epub")
			if !ok || len(stem) > 100 || !utf8.ValidString(stem) || seen[stem] {
				t.Errorf("invalid or repeated server filename %q (attempt %d)", got, attempt)
			}
			seen[stem] = true
		}
	}
}
