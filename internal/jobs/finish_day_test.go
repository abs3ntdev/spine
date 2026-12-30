package jobs

import (
	"testing"
	"time"
)

func TestFinishDay(t *testing.T) {
	west, east := time.FixedZone("west", -8*3600), time.FixedZone("east", 9*3600)
	for _, tc := range []struct {
		name string
		at   time.Time
		zone *time.Location
		want string
	}{
		{"evening in the west", time.Date(2025, 3, 5, 7, 50, 0, 0, time.UTC), west, "2025-03-04"},
		{"morning in the east", time.Date(2025, 3, 4, 22, 0, 0, 0, time.UTC), east, "2025-03-05"},
		{"imported date", time.Date(2025, 3, 5, 0, 0, 0, 0, time.UTC), west, "2025-03-05"},
		{"imported date read back in local time", time.Date(2025, 3, 4, 16, 0, 0, 0, west), west, "2025-03-05"},
	} {
		if got := finishDay(tc.at, tc.zone).Format(time.DateOnly); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}
