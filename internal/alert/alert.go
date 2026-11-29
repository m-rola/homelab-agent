// Package alert turns check results into notifications: an alert once a check has failed
// FailAfter times in a row, optional reminders while it stays failing, and a recovery message
// when it is fine again. State survives restarts (JSON file), so a reboot neither repeats
// alerts nor loses the recovery message.
package alert

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/m-rola/homelab-agent/internal/check"
)

// Kind of a notification.
type Kind string

const (
	Alert    Kind = "alert"
	Reminder Kind = "reminder"
	Recovery Kind = "recovery"
)

// Event is one message to send.
type Event struct {
	Kind   Kind
	Result check.Result
	Since  time.Time // when the check started failing
}

// CheckState is the persisted state of one check.
type CheckState struct {
	ConsecutiveFails int          `json:"consecutive_fails"`
	FailingSince     time.Time    `json:"failing_since,omitzero"`
	Alerting         bool         `json:"alerting"`
	LastNotified     time.Time    `json:"last_notified,omitzero"`
	Last             check.Result `json:"last"`
}

// State is everything the agent remembers between runs.
type State struct {
	Checks         map[string]*CheckState `json:"checks"`
	LastReportDate string                 `json:"last_report_date,omitempty"` // YYYY-MM-DD
}

// Policy decides when to notify.
type Policy struct {
	FailAfter   int
	RepeatEvery time.Duration
}

// NewState returns an empty state.
func NewState() *State { return &State{Checks: map[string]*CheckState{}} }

// Apply updates the state with one run's results and returns the notifications to send.
// Checks that are no longer configured are forgotten.
func (p Policy) Apply(s *State, results []check.Result, now time.Time) []Event {
	var events []Event
	seen := map[string]bool{}
	for _, r := range results {
		seen[r.ID] = true
		cs := s.Checks[r.ID]
		if cs == nil {
			cs = &CheckState{}
			s.Checks[r.ID] = cs
		}
		cs.Last = r

		if !r.Failed() {
			if cs.Alerting {
				events = append(events, Event{Kind: Recovery, Result: r, Since: cs.FailingSince})
			}
			*cs = CheckState{Last: r}
			continue
		}

		if cs.ConsecutiveFails == 0 {
			cs.FailingSince = now
		}
		cs.ConsecutiveFails++
		switch {
		case !cs.Alerting && cs.ConsecutiveFails >= p.FailAfter:
			cs.Alerting, cs.LastNotified = true, now
			events = append(events, Event{Kind: Alert, Result: r, Since: cs.FailingSince})
		case cs.Alerting && p.RepeatEvery > 0 && now.Sub(cs.LastNotified) >= p.RepeatEvery:
			cs.LastNotified = now
			events = append(events, Event{Kind: Reminder, Result: r, Since: cs.FailingSince})
		}
	}
	for id := range s.Checks {
		if !seen[id] {
			delete(s.Checks, id)
		}
	}
	return events
}

// Load reads the state file; a missing file is an empty state.
func Load(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return NewState(), nil
	}
	if err != nil {
		return nil, err
	}
	s := NewState()
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("state %s: %w", path, err)
	}
	if s.Checks == nil {
		s.Checks = map[string]*CheckState{}
	}
	return s, nil
}

// Save writes the state atomically (temporary file + rename).
func Save(path string, s *State) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
