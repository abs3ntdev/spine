package kosync

const (
	historyDays  = 730
	historyBytes = (historyDays + 7) / 8
)

// Only validated values go into the JSONB snapshot. Daily rows are separate.
type counterStats struct {
	Version   int      `json:"v"`
	Device    string   `json:"device,omitempty"`
	Sessions  int64    `json:"sessions"`
	Seconds   int64    `json:"seconds"`
	Pages     int64    `json:"pages"`
	TOD       [4]int64 `json:"tod"`
	DOW       [7]int64 `json:"dow"`
	AnchorDay int64    `json:"anchor_day,omitempty"`
	History   []byte   `json:"history_b64,omitempty"`
	Streak    int64    `json:"streak,omitempty"`
	counterMetadata
}

type counterMetadata struct {
	Completed    int64 `json:"completed"` // Global count or 0/1 for a book.
	AvgFwd       int64 `json:"avg_fwd"`
	PaceN        int64 `json:"pace_n"`
	ETA          int64 `json:"eta"`
	StartManual  bool  `json:"start_manual"`
	FinishManual bool  `json:"finish_manual"`
	StartDate    int64 `json:"start_date"`
	FinishedDate int64 `json:"finished_date"`
}

func (item *counterItem) merge(old counterStats) {
	s := &item.stats
	regressed := s.Sessions < old.Sessions || s.Seconds < old.Seconds || s.Pages < old.Pages
	other := old.counterMetadata
	if regressed {
		// Prefer the current metadata, but keep both sets of dates for legacy union.
		other, s.counterMetadata = s.counterMetadata, old.counterMetadata
	}
	if regressed || s.Device == "" {
		s.Device = old.Device
	}
	if item.untagged {
		// Even without reading time, a manual finish is evidence of a completion.
		// An implicit zero lifetime cannot distinguish a reset from an edit.
		s.Completed = max(s.Completed, other.Completed)
		if other.StartDate != 0 && (s.StartDate == 0 || other.StartDate < s.StartDate) {
			s.StartDate, s.StartManual = other.StartDate, other.StartManual
		}
		if other.FinishedDate > s.FinishedDate {
			s.FinishedDate, s.FinishManual = other.FinishedDate, other.FinishManual
		}
	}
	s.Sessions = max(s.Sessions, old.Sessions)
	s.Seconds = max(s.Seconds, old.Seconds)
	s.Pages = max(s.Pages, old.Pages)
	s.Streak = max(s.Streak, old.Streak)
	for i := range s.TOD {
		s.TOD[i] = max(s.TOD[i], old.TOD[i])
	}
	for i := range s.DOW {
		s.DOW[i] = max(s.DOW[i], old.DOW[i])
	}
	s.mergeHistory(old)
}

func (s *counterStats) mergeHistory(old counterStats) {
	// Start with the newest bitmap. Offsets are LSB-first and grow into
	// the past, so the older bitmap shifts by the difference in anchors.
	if s.AnchorDay < old.AnchorDay || s.History == nil {
		s.AnchorDay, old.AnchorDay = old.AnchorDay, s.AnchorDay
		s.History, old.History = old.History, s.History
	}
	if s.History == nil {
		return
	}
	s.History[historyBytes-1] &= (1 << (historyDays % 8)) - 1
	if old.History == nil {
		return
	}
	delta := s.AnchorDay - old.AnchorDay
	for i := int64(0); i+delta < historyDays; i++ {
		if old.History[i/8]&(1<<(i%8)) != 0 {
			bit := i + delta
			s.History[bit/8] |= 1 << (bit % 8)
		}
	}
}
