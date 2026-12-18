package library

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestImportSeriesSourcePrecedence(t *testing.T) {
	parsed := &epub.Metadata{
		Series: []model.SeriesMembership{
			{Name: "Collection", Position: new(0.0), Primary: true},
			{Name: "Universe", Position: new(1.23456)},
		},
		SeriesName:  "Collection",
		SeriesIndex: new(0.0),
	}
	hc := &model.HardcoverBook{Series: []model.SeriesMembership{{Name: "Cycle"}, {Name: "Other"}}}
	series, err := importSeries(ImportParams{HardcoverBook: hc}, parsed)
	require.NoError(t, err)
	// The EPUB position must not leak into an unnumbered Hardcover series.
	require.Equal(t, []model.SeriesMembership{{Name: "Cycle", Primary: true}, {Name: "Other"}}, series)

	hc.Series = []model.SeriesMembership{}
	series, err = importSeries(ImportParams{HardcoverBook: hc}, parsed)
	require.NoError(t, err)
	require.Equal(t, parsed.Series, series)
}

func TestInvalidSeriesMemberships(t *testing.T) {
	for name, input := range map[string][]model.SeriesMembership{
		"blank":             {{Name: " \t"}},
		"invalid text":      {{Name: "A\x00"}},
		"duplicate name":    {{Name: "A"}, {Name: " a "}},
		"duplicate id":      {{Name: "A", HardcoverID: new(int64(1))}, {Name: "B", HardcoverID: new(int64(1))}},
		"nonpositive id":    {{Name: "A", HardcoverID: new(int64(0))}},
		"duplicate URI":     {{Name: "A", Identifier: "urn:1"}, {Name: "B", Identifier: " urn:1 "}},
		"multiple primary":  {{Name: "A", Primary: true}, {Name: "B", Primary: true}},
		"NaN position":      {{Name: "A", Position: new(math.NaN())}},
		"infinite position": {{Name: "A", Position: new(math.Inf(-1))}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := UpdateBookParams{Series: &input}.updatedSeries(nil)
			require.ErrorIs(t, err, ErrInvalidSeries)
		})
	}
}

func TestSeriesPatchCompatibility(t *testing.T) {
	input := []model.SeriesMembership{
		{Name: "B", Position: new(0.0)},
		{Name: " A ", Identifier: "urn:1", Primary: true, Position: new(1.23456)},
		{Name: "C"},
	}
	params := UpdateBookParams{Series: &input, ClearSeries: true, SeriesIndex: new(7.0)}
	series, err := params.updatedSeries(nil)
	require.NoError(t, err)
	require.Equal(t, []model.SeriesMembership{
		{Name: "A", Identifier: "urn:1", Primary: true, Position: new(1.23456)},
		{Name: "B", Position: new(0.0)},
		{Name: "C"},
	}, series)
	require.Equal(t, " A ", input[1].Name)

	patched, err := UpdateBookParams{ClearSeriesIndex: true}.updatedSeries(series)
	require.NoError(t, err)
	require.Equal(t, model.SeriesMembership{Name: "A", Identifier: "urn:1", Primary: true}, patched[0])
	require.Equal(t, series[1:], patched[1:])
	require.NotNil(t, series[0].Position)

	cleared, err := UpdateBookParams{Series: &[]model.SeriesMembership{}}.updatedSeries(series)
	require.NoError(t, err)
	require.Equal(t, []model.SeriesMembership{}, cleared)
}
