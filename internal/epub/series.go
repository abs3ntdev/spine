package epub

import (
	"math"
	"strconv"
	"strings"

	"github.com/abs3ntdev/spine/internal/model"
)

const hardcoverSeriesPrefix = "urn:hardcover:series:"

// Refinements may precede their collection or be interleaved with other series.
type opfCollection struct {
	series bool
	member model.SeriesMembership
}

func (c *opfCollection) refine(property, text string) {
	switch strings.ToLower(property) {
	case "collection-type":
		c.series = strings.EqualFold(text, "series")
	case "group-position":
		c.member.Position = parseSeriesPosition(text)
	case "dcterms:identifier":
		c.member.Identifier = text
		c.member.HardcoverID = nil
		if raw, ok := strings.CutPrefix(text, hardcoverSeriesPrefix); ok {
			if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
				c.member.HardcoverID = &id
			}
		}
	}
}

func parseSeriesPosition(text string) *float64 {
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return &value
}

func formatSeriesPosition(value *float64) string {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
		return ""
	}
	return strconv.FormatFloat(*value, 'f', -1, 64)
}

func (p *parsedOPF) resolveSeries(order []string, calibre model.SeriesMembership) {
	for _, id := range order {
		c := p.collections[id]
		if c.series && c.member.Name != "" {
			p.meta.Series = append(p.meta.Series, c.member)
		}
	}
	if len(p.meta.Series) == 0 {
		if calibre.Name == "" {
			return
		}
		p.meta.Series = []model.SeriesMembership{calibre}
	}
	primary := &p.meta.Series[0]
	primary.Primary = true
	if primary.Position == nil && primary.Name == calibre.Name {
		primary.Position = calibre.Position
	}
	p.meta.SeriesName = primary.Name
	p.meta.SeriesIndex = primary.Position
}

func (m Metadata) seriesForWrite() []model.SeriesMembership {
	if m.Series == nil {
		if m.SeriesName == "" {
			return nil // No series edit requested.
		}
		return []model.SeriesMembership{{Name: m.SeriesName, Position: m.SeriesIndex}}
	}

	// Move the first marked primary to the front without mutating the caller's
	// slice or changing the relative order of the secondary memberships.
	series := make([]model.SeriesMembership, 0, len(m.Series))
	primary := -1
	for _, member := range m.Series {
		member.Name = strings.TrimSpace(member.Name)
		if member.Name == "" {
			continue
		}
		if member.Primary && primary < 0 {
			primary = len(series)
		}
		series = append(series, member)
	}
	if primary > 0 {
		first := series[primary]
		copy(series[1:], series[:primary])
		series[0] = first
	}
	return series
}

func seriesIdentifier(member model.SeriesMembership) string {
	if id := strings.TrimSpace(member.Identifier); id != "" {
		return id
	}
	if member.HardcoverID != nil && *member.HardcoverID > 0 {
		return hardcoverSeriesPrefix + strconv.FormatInt(*member.HardcoverID, 10)
	}
	return ""
}
