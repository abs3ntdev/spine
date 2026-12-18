package epub

import (
	"archive/zip"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abs3ntdev/spine/internal/model"
	"github.com/stretchr/testify/require"
)

func seriesEPUB(t *testing.T, version, metadata string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "book.epub")
	pkg := `<package xmlns="http://www.idpf.org/2007/opf" version="` + version + `" unique-identifier="uid">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
  <dc:identifier id="uid">urn:uuid:book</dc:identifier>
  <dc:title>The Great Change</dc:title><dc:language>en</dc:language>` + metadata + `
</metadata>
<manifest><item id="spine-series-2" href="ch.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="spine-series-2"/></spine></package>`
	if version == "3.0" {
		// This collection's own metadata does not describe the publication.
		pkg = strings.TrimSuffix(pkg, "</package>") + `<collection role="preview"><metadata>
  <meta property="belongs-to-collection" id="preview">Preview only</meta>
  <meta property="collection-type" refines="#preview">series</meta>
</metadata><link href="ch.xhtml"/></collection></package>`
	}
	data := buildZipBytes(t, map[string]string{"book.opf": pkg, "ch.xhtml": fixtureChapter0})
	require.NoError(t, os.WriteFile(file, data, 0o600))
	return file
}

func seriesOPF(t *testing.T, file string) []byte {
	t.Helper()
	zr, err := zip.OpenReader(file)
	require.NoError(t, err)
	defer zr.Close()
	data, err := readZipEntry(&zr.Reader, "book.opf")
	require.NoError(t, err)
	return data
}

func TestGreatChangeSeries(t *testing.T) {
	file := seriesEPUB(t, "3.0", "")
	world := model.SeriesMembership{
		Name: "First Law World", Primary: true, Position: new(11.0),
		Identifier: "https://hardcover.app/series/first-law-world",
	}
	age := model.SeriesMembership{
		Name: "The Age of Madness", Position: new(0.0),
		Identifier: "https://hardcover.app/series/the-age-of-madness",
	}
	meta := Metadata{Series: []model.SeriesMembership{age, world}, SeriesName: "Stale", SeriesIndex: new(7.0)}
	for range 2 {
		require.NoError(t, BakeMetadata(file, file, meta))
	}
	require.Equal(t, age, meta.Series[0], "baking must not reorder the caller's slice")
	picco := filepath.Join(t.TempDir(), "picco.epub")
	require.NoError(t, OptimizeForPicco(file, picco, 800))
	data := seriesOPF(t, picco)
	require.Equal(t, seriesOPF(t, file), data)
	got, err := ParseMetadata(picco)
	require.NoError(t, err)
	require.Equal(t, []model.SeriesMembership{world, age}, got.Series)
	require.Equal(t, world.Name, got.SeriesName)
	require.Equal(t, world.Position, got.SeriesIndex)
	require.Equal(t, "The Great Change", got.Title)

	// Check the wire format independently of our own reader.
	var doc struct {
		Meta []struct {
			ID       string `xml:"id,attr"`
			Name     string `xml:"name,attr"`
			Content  string `xml:"content,attr"`
			Property string `xml:"property,attr"`
			Refines  string `xml:"refines,attr"`
			Text     string `xml:",chardata"`
		} `xml:"metadata>meta"`
	}
	require.NoError(t, xml.Unmarshal(data, &doc))
	legacy := map[string][]string{}
	collections := []string{}
	refs := []string{}
	refinements := map[string]map[string]string{}
	for _, m := range doc.Meta {
		switch {
		case m.Name != "":
			legacy[m.Name] = append(legacy[m.Name], m.Content)
		case m.Property == "belongs-to-collection":
			require.NotEmpty(t, m.ID)
			require.NotEqual(t, "spine-series-2", m.ID)
			collections = append(collections, m.Text)
			refs = append(refs, "#"+m.ID)
			refinements["#"+m.ID] = map[string]string{}
		}
	}
	require.Equal(t, []string{world.Name, age.Name}, collections)
	require.Len(t, refinements, 2)
	require.Equal(t, map[string][]string{"calibre:series": {world.Name}, "calibre:series_index": {"11"}}, legacy)
	for _, m := range doc.Meta {
		if m.Refines != "" {
			require.Contains(t, refinements, m.Refines)
			require.NotContains(t, refinements[m.Refines], m.Property)
			refinements[m.Refines][m.Property] = m.Text
		}
	}
	require.Equal(t, map[string]string{
		"collection-type": "series", "group-position": "11", "dcterms:identifier": world.Identifier,
	}, refinements[refs[0]])
	require.Equal(t, map[string]string{
		"collection-type": "series", "group-position": "0", "dcterms:identifier": age.Identifier,
	}, refinements[refs[1]])
}

func TestSeriesEdits(t *testing.T) {
	const other = `<meta property="belongs-to-collection" id="spine-series">Imprint</meta>
    <meta property="collection-type" refines="#spine-series">set</meta>
    <meta property="group-position" refines="#spine-series">9</meta>
    <meta property="dcterms:identifier" refines="#spine-series">set-id</meta>
    <meta property="dcterms:identifier">document-id</meta>`
	file := seriesEPUB(t, "3.0", other+`
    <meta property="alternate-script" refines="#old-id">Old</meta>
    <meta property="dcterms:identifier" id="old-id" refines="#a">A&amp;B</meta>
    <meta property="group-position" refines="#b">0.5</meta>
    <meta property="belongs-to-collection" id="a">First</meta>
    <meta property="belongs-to-collection" id="b">Second</meta>
    <meta property="collection-type" refines="#b">series</meta>
    <meta property="collection-type" refines="#a">series</meta>
    <meta name="calibre:series" content="Second"/>
    <meta name="calibre:series_index" content="8"/>`)
	require.NoError(t, BakeMetadata(file, file, Metadata{Title: "Edited"}))
	got, err := ParseMetadata(file)
	require.NoError(t, err)
	require.Nil(t, got.SeriesIndex, "the primary has no position")
	require.Equal(t, []model.SeriesMembership{
		{Name: "First", Primary: true, Identifier: "A&B"}, {Name: "Second", Position: new(0.5)},
	}, got.Series)

	changed := []model.SeriesMembership{
		{Name: `A & <B> "C"`, Position: new(2.75), Identifier: "urn:one&two"},
		{Name: "Unnumbered", HardcoverID: new(int64(42))},
	}
	for range 2 {
		require.NoError(t, BakeMetadata(file, file, Metadata{Series: changed}))
		data := string(seriesOPF(t, file))
		for line := range strings.Lines(other) {
			require.Contains(t, data, strings.TrimSpace(line))
		}
		require.Contains(t, data, "Preview only")
		require.NotContains(t, data, "old-id")
		got, err = ParseMetadata(file)
		require.NoError(t, err)
		require.Len(t, got.Series, 2)
		require.Equal(t, changed[0].Name, got.SeriesName)
		require.Equal(t, changed[0].Identifier, got.Series[0].Identifier)
		require.Equal(t, changed[0].Position, got.SeriesIndex)
		require.Nil(t, got.Series[1].Position)
		require.Equal(t, "urn:hardcover:series:42", got.Series[1].Identifier)
		require.Equal(t, changed[1].HardcoverID, got.Series[1].HardcoverID)
	}
	got.Series = []model.SeriesMembership{}
	require.NoError(t, BakeMetadata(file, file, *got))
	data := string(seriesOPF(t, file))
	for line := range strings.Lines(other) {
		require.Contains(t, data, strings.TrimSpace(line))
	}
	require.NotContains(t, data, "calibre:series")
	require.NotContains(t, data, "urn:hardcover:")
	got, err = ParseMetadata(file)
	require.NoError(t, err)
	require.Empty(t, got.Series)
	require.Empty(t, got.SeriesName)
	require.Nil(t, got.SeriesIndex)
}

func TestSeriesEPUB2(t *testing.T) {
	file := seriesEPUB(t, "2.0", `<meta name="calibre:series" content="Old"/>`)
	primary := model.SeriesMembership{Name: "A & B", Primary: true, Position: new(0.0)}
	meta := Metadata{Series: []model.SeriesMembership{{Name: "Other", Position: new(3.0)}, primary}}
	require.NoError(t, BakeMetadata(file, file, meta))
	got, err := ParseMetadata(file)
	require.NoError(t, err)
	require.Equal(t, []model.SeriesMembership{primary}, got.Series)
	require.Equal(t, primary.Name, got.SeriesName)
	require.Equal(t, primary.Position, got.SeriesIndex)
	data := string(seriesOPF(t, file))
	require.Contains(t, data, `version="2.0"`)
	require.NotContains(t, data, "property=")
	require.NotContains(t, data, "Other")
	require.NoError(t, BakeMetadata(file, file, Metadata{Series: []model.SeriesMembership{}}))
	require.NotContains(t, string(seriesOPF(t, file)), "calibre:series")
}
