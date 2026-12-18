package library

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/model"
)

var (
	ErrInvalidSeries = errors.New("invalid series membership")
	ErrNoSeries      = errors.New("no series available from Hardcover")
	ErrSeriesLookup  = errors.New("Hardcover series lookup failed")
)

// Keep the selected primary first without changing the caller's slice or the
// relative order of secondary memberships. An unmarked list uses its first row.
func normalizeSeries(input []model.SeriesMembership) ([]model.SeriesMembership, error) {
	series := make([]model.SeriesMembership, 0, len(input))
	names := make(map[string]bool, len(input))
	identifiers := make(map[string]bool, len(input))
	ids := make(map[int64]bool, len(input))
	primary := -1
	for i, m := range input {
		m.Name = strings.TrimSpace(m.Name)
		m.Identifier = strings.TrimSpace(m.Identifier)
		if m.Name == "" || !validSeriesText(m.Name) {
			return nil, fmt.Errorf("%w: missing or invalid name at index %d", ErrInvalidSeries, i)
		}
		key := strings.ToLower(m.Name)
		if names[key] {
			return nil, fmt.Errorf("%w: duplicate name %q", ErrInvalidSeries, m.Name)
		}
		names[key] = true
		if m.Identifier != "" {
			if !validSeriesText(m.Identifier) || identifiers[m.Identifier] {
				return nil, fmt.Errorf("%w: invalid or duplicate identifier at index %d", ErrInvalidSeries, i)
			}
			identifiers[m.Identifier] = true
		}
		if id := m.HardcoverID; id != nil {
			if *id <= 0 || ids[*id] {
				return nil, fmt.Errorf("%w: invalid or duplicate Hardcover ID at index %d", ErrInvalidSeries, i)
			}
			ids[*id] = true
		}
		if !validSeriesPosition(m.Position) {
			return nil, fmt.Errorf("%w: non-finite position at index %d", ErrInvalidSeries, i)
		}
		if m.Primary {
			if primary >= 0 {
				return nil, fmt.Errorf("%w: multiple primary series", ErrInvalidSeries)
			}
			primary = i
		}
		series = append(series, m)
	}
	if primary > 0 {
		chosen := series[primary]
		copy(series[1:], series[:primary])
		series[0] = chosen
	}
	if len(series) > 0 {
		series[0].Primary = true
	}
	return series, nil
}

func validSeriesPosition(p *float64) bool {
	return p == nil || (!math.IsNaN(*p) && !math.IsInf(*p, 0))
}

func validSeriesText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r < ' ' && r != '\t' && r != '\n' && r != '\r'
	})
}

func setBookSeries(book *model.Book, series []model.SeriesMembership) {
	book.Series = series
	book.SeriesName, book.SeriesIndex = primarySeries(series)
}

func primarySeries(series []model.SeriesMembership) (*string, *float64) {
	if len(series) == 0 {
		return nil, nil
	}
	return &series[0].Name, series[0].Position
}

func sameSeries(a, b []model.SeriesMembership) bool {
	return slices.EqualFunc(a, b, func(x, y model.SeriesMembership) bool {
		return x.Name == y.Name && x.Identifier == y.Identifier && x.Featured == y.Featured &&
			x.Primary == y.Primary && sameValue(x.Position, y.Position) && sameValue(x.HardcoverID, y.HardcoverID)
	})
}

func sameValue[T comparable](x, y *T) bool {
	return x == y || (x != nil && y != nil && *x == *y)
}

func hardcoverSeries(hc *model.HardcoverBook) []model.SeriesMembership {
	if hc == nil {
		return nil
	}
	if hc.Series != nil {
		return hc.Series
	}
	if hc.SeriesName != nil && strings.TrimSpace(*hc.SeriesName) != "" {
		return []model.SeriesMembership{{Name: *hc.SeriesName, Position: hc.SeriesIndex}}
	}
	return nil
}

func importSeries(p ImportParams, parsed *epub.Metadata) ([]model.SeriesMembership, error) {
	series, err := normalizeSeries(hardcoverSeries(p.HardcoverBook))
	if err != nil || len(series) == 0 {
		input := parsed.Series
		if input == nil && strings.TrimSpace(parsed.SeriesName) != "" {
			input = []model.SeriesMembership{{Name: parsed.SeriesName, Position: parsed.SeriesIndex}}
		}
		series, err = normalizeSeries(input)
		if err != nil {
			return nil, err
		}
	}
	overrides := UpdateBookParams{SeriesName: p.SeriesName, SeriesIndex: p.SeriesIndex}
	return overrides.updatedSeries(series)
}

// Legacy patches edit only the primary, retaining other memberships. A rename
// must not carry an unrelated series' external identity over to the new name.
func (p UpdateBookParams) updatedSeries(current []model.SeriesMembership) ([]model.SeriesMembership, error) {
	if p.Series != nil {
		return normalizeSeries(*p.Series)
	}
	if p.ClearSeries || (p.SeriesName != nil && strings.TrimSpace(*p.SeriesName) == "") {
		return []model.SeriesMembership{}, nil
	}
	if p.SeriesName == nil && p.SeriesIndex == nil && !p.ClearSeriesIndex {
		return current, nil
	}
	if !validSeriesPosition(p.SeriesIndex) {
		return nil, fmt.Errorf("%w: non-finite series index", ErrInvalidSeries)
	}
	series := slices.Clone(current)
	if len(series) == 0 {
		if p.SeriesName == nil {
			return []model.SeriesMembership{}, nil
		}
		series = append(series, model.SeriesMembership{})
	}
	if p.SeriesName != nil {
		name := strings.TrimSpace(*p.SeriesName)
		if !strings.EqualFold(name, series[0].Name) {
			series[0] = model.SeriesMembership{Position: series[0].Position}
		}
		series[0].Name = name
	}
	if p.SeriesIndex != nil || p.ClearSeriesIndex {
		series[0].Position = p.SeriesIndex
	}
	return normalizeSeries(series)
}

// A targeted refresh uses only the locked book's link, not any client-supplied
// match. Never unlock or erase manual data on an absent or unusable response.
func (s *Service) refreshSeries(
	ctx context.Context,
	book *model.Book,
	token string,
) ([]model.SeriesMembership, error) {
	if book.HardcoverID == nil {
		return nil, ErrNoSeries
	}
	if !s.hc.HasToken(token) {
		return nil, ErrSeriesLookup
	}
	hc, err := s.hc.GetBook(ctx, token, *book.HardcoverID)
	if err != nil {
		return nil, ErrSeriesLookup
	}
	series, err := normalizeSeries(hardcoverSeries(hc))
	if err != nil {
		return nil, ErrSeriesLookup
	}
	if len(series) == 0 {
		return nil, ErrNoSeries
	}
	return series, nil
}
