package kosync

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	legacyCounterID = "00000000000000000000000000000000"
	counterBatchMax = 20
)

var counterIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (route counterRoute) counterID(m map[string]any) (string, error) {
	raw, present := m["counter_id"]
	if !present && !route.requireIDs {
		return legacyCounterID, nil
	}
	id, _ := raw.(string)
	if !counterIDRe.MatchString(id) {
		return "", errors.New("Invalid counter_id")
	}
	return id, nil
}

func (route counterRoute) decode(body []byte) (*counterBatch, error) {
	if !json.Valid(body) || !utf8.Valid(body) {
		return nil, errors.New("Invalid counters")
	}
	val, err := decodeUseNumber(body)
	m, ok := val.(map[string]any)
	if err != nil || !ok {
		return nil, errors.New("Invalid counters")
	}
	deviceID, _ := m["device_id"].(string)
	invalidDevice := strings.TrimSpace(deviceID) == "" || strings.ContainsRune(deviceID, 0)
	if invalidDevice || len(deviceID) > 128 {
		return nil, errors.New("Invalid device_id")
	}
	raw := []any{m}
	if route.books {
		raw, _ = m["items"].([]any)
		if len(raw) == 0 || len(raw) > counterBatchMax {
			return nil, errors.New("Invalid items")
		}
	}
	b := &counterBatch{deviceID: deviceID, items: make([]counterItem, len(raw))}
	for i, v := range raw {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("Invalid item")
		}
		if err := route.decodeItem(obj, &b.items[i]); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (route counterRoute) decodeItem(m map[string]any, item *counterItem) error {
	id, err := route.counterID(m)
	if err != nil {
		return err
	}
	_, tagged := m["counter_id"]
	item.id, item.untagged = id, !tagged
	if route.books {
		item.document, _ = m["document"].(string)
		if err := ValidateDocument(item.document); err != nil {
			return err
		}
		if SessionDocRe.MatchString(item.document) {
			item.document = strings.ToLower(item.document)
		}
	}
	if err := item.stats.decode(m, route.books); err != nil {
		return err
	}
	raw, present := m["daily"]
	if !present {
		return nil
	}
	days, ok := raw.([]any)
	if !ok || len(days) > counterBatchMax {
		return errors.New("Invalid daily")
	}
	item.days = make([]counterDay, len(days))
	for i, v := range days {
		day, _ := v.(map[string]any)
		// Never inherit the snapshot ID, including on the legacy endpoints.
		dayID, err := route.counterID(day)
		if err != nil {
			return err
		}
		text, _ := day["date"].(string)
		date, err := time.Parse(time.DateOnly, text)
		if err != nil || date.Year() == 0 {
			return errors.New("Invalid date")
		}
		seconds, err := parseRequiredUint(day, "seconds", U32Max)
		if err != nil {
			return err
		}
		item.days[i] = counterDay{id: dayID, date: date, seconds: seconds}
	}
	return nil
}

func (s *counterStats) decode(m map[string]any, book bool) error {
	hasReading := m["sessions"] != nil || m["seconds"] != nil || m["pages"] != nil
	if !hasReading && m["completed"] == nil {
		return errors.New("Missing counters")
	}
	s.Version = 5
	if raw, present := m["v"]; present {
		if _, ok := asStrictInt(raw, 5, 5); !ok {
			return errors.New("Invalid v")
		}
	}
	if raw, present := m["device"]; present {
		name, ok := raw.(string)
		if !ok || len(name) > 128 || strings.ContainsRune(name, 0) {
			return errors.New("Invalid device")
		}
		s.Device = name
	}
	fields := map[string]*int64{"sessions": &s.Sessions, "seconds": &s.Seconds, "pages": &s.Pages}
	if book {
		fields["avg_fwd"], fields["pace_n"], fields["eta"] = &s.AvgFwd, &s.PaceN, &s.ETA
		fields["start_date"], fields["finished_date"] = &s.StartDate, &s.FinishedDate
		if err := s.decodeBookFlags(m); err != nil {
			return err
		}
	} else {
		fields["completed"], fields["streak"] = &s.Completed, &s.Streak
		if err := s.decodeHistory(m); err != nil {
			return err
		}
	}
	for key, dst := range fields {
		if _, present := m[key]; present {
			n, err := parseRequiredUint(m, key, U32Max)
			if err != nil {
				return err
			}
			*dst = n
		}
	}
	for key, dst := range map[string][]int64{"tod": s.TOD[:], "dow": s.DOW[:]} {
		raw, present := m[key]
		if !present {
			continue
		}
		values, _ := raw.([]any)
		if len(values) != len(dst) {
			return errors.New("Invalid " + key)
		}
		for i, v := range values {
			n, ok := asStrictUint(v, U32Max)
			if !ok {
				return errors.New("Invalid " + key)
			}
			dst[i] = n
		}
	}
	return nil
}

func (s *counterStats) decodeBookFlags(m map[string]any) error {
	var completed bool
	flags := map[string]*bool{"start_manual": &s.StartManual, "finish_manual": &s.FinishManual, "completed": &completed}
	for key, dst := range flags {
		raw, present := m[key]
		if !present {
			continue
		}
		value, ok := raw.(bool)
		if !ok {
			return errors.New("Invalid " + key)
		}
		*dst = value
	}
	if completed {
		s.Completed = 1
	}
	return nil
}

func (s *counterStats) decodeHistory(m map[string]any) error {
	raw, hasHistory := m["history_b64"]
	_, hasAnchor := m["anchor_day"]
	if !hasHistory && !hasAnchor {
		return nil
	}
	day, err := parseRequiredUint(m, "anchor_day", U32Max)
	if err != nil {
		return err
	}
	text, _ := raw.(string)
	bits, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || len(bits) != historyBytes || len(text) != base64.StdEncoding.EncodedLen(historyBytes) {
		return errors.New("Invalid history_b64")
	}
	s.AnchorDay, s.History = day, bits
	return nil
}
