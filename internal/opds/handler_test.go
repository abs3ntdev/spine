package opds

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestAcquisitionLength(t *testing.T) {
	standard := model.BookFile{Variant: model.VariantStandard, SizeBytes: 4096}
	picco := model.BookFile{Variant: model.VariantPicco, SizeBytes: 1024}
	for _, tc := range []struct {
		name    string
		variant string
		files   []model.BookFile
		length  string
	}{
		{name: "pending Picco", variant: model.VariantPicco, files: []model.BookFile{standard}},
		{name: "generated Picco", variant: model.VariantPicco, files: []model.BookFile{standard, picco}, length: "1024"},
		{name: "standard", variant: model.VariantStandard, files: []model.BookFile{picco, standard}, length: "4096"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), feedMetaKey{}, feedContext{variant: tc.variant})
			req := httptest.NewRequest(http.MethodGet, "/opds/all", nil).WithContext(ctx)
			rec := httptest.NewRecorder()
			result := &library.ListBooksResult{Items: []model.BookDetail{{Files: tc.files}}, Total: 1}
			h := Handler{}
			h.writeAcquisitionFeed(
				rec,
				req,
				"urn:spine:all",
				"All Books",
				"/all",
				"",
				result,
				1,
				defaultPageLimit,
			)

			var feed struct {
				Links []struct {
					Rel    string  `xml:"rel,attr"`
					Length *string `xml:"length,attr"`
				} `xml:"entry>link"`
			}
			if err := xml.Unmarshal(rec.Body.Bytes(), &feed); err != nil {
				t.Fatal(err)
			}
			for _, link := range feed.Links {
				if link.Rel != relAcquisition {
					continue
				}
				if tc.length == "" {
					if link.Length != nil {
						t.Fatalf("expected no length before generation, got %q", *link.Length)
					}
					return
				}
				if link.Length == nil || *link.Length != tc.length {
					t.Fatalf("want length %s in %s", tc.length, rec.Body)
				}
				return
			}
			t.Fatal("missing acquisition link")
		})
	}
}
