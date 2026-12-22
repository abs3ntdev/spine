package library

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/model"
)

// CompanionReadingDays returns the reading log's unwindowed measurements.
// Both Date#getTimezoneOffset and PostgreSQL POSIX zone names use west-positive
// offsets. The device's own dates and session offsets remain authoritative.
func (s *Service) CompanionReadingDays(ctx context.Context, userID uuid.UUID, west int) ([]model.ReadingDay, error) {
	sign := "+"
	if west < 0 {
		sign, west = "-", -west
	}
	name := fmt.Sprintf("UTC%s%d:%02d:%02d", sign, west/3600, west/60%60, west%60)
	days, _, err := s.readingDays(ctx, userID, time.FixedZone(name, 0))
	if err != nil {
		return nil, err
	}
	out := make([]model.ReadingDay, len(days))
	for i := range days {
		out[i] = days[i].ReadingDay
	}
	return out, nil
}
