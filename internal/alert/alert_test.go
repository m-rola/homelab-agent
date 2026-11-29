package alert

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/m-rola/homelab-agent/internal/check"
)

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func res(id string, s check.Status) []check.Result {
	return []check.Result{{ID: id, Name: id, Status: s, Summary: string(s)}}
}

func kinds(events []Event) []Kind {
	var k []Kind
	for _, e := range events {
		k = append(k, e.Kind)
	}
	return k
}

func TestAlertAfterConsecutiveFailures(t *testing.T) {
	p := Policy{FailAfter: 3}
	s := NewState()
	for i := 0; i < 2; i++ {
		if ev := p.Apply(s, res("disk", check.Fail), t0.Add(time.Duration(i)*time.Minute)); len(ev) != 0 {
			t.Fatalf("run %d: got %v, want no events before FailAfter", i+1, kinds(ev))
		}
	}
	ev := p.Apply(s, res("disk", check.Fail), t0.Add(2*time.Minute))
	if len(ev) != 1 || ev[0].Kind != Alert {
		t.Fatalf("third failure: got %v, want one alert", kinds(ev))
	}
	if !ev[0].Since.Equal(t0) {
		t.Errorf("since = %v, want first failure %v", ev[0].Since, t0)
	}
	if ev := p.Apply(s, res("disk", check.Fail), t0.Add(3*time.Minute)); len(ev) != 0 {
		t.Fatalf("still failing without RepeatEvery: got %v, want silence", kinds(ev))
	}
}

func TestFlapResetsCounter(t *testing.T) {
	p := Policy{FailAfter: 2}
	s := NewState()
	p.Apply(s, res("dns", check.Fail), t0)
	p.Apply(s, res("dns", check.OK), t0.Add(time.Minute))
	if ev := p.Apply(s, res("dns", check.Fail), t0.Add(2*time.Minute)); len(ev) != 0 {
		t.Fatalf("one failure after OK must not alert, got %v", kinds(ev))
	}
}

func TestRecoveryOnlyAfterAlert(t *testing.T) {
	p := Policy{FailAfter: 2}
	s := NewState()
	p.Apply(s, res("x", check.Fail), t0)
	if ev := p.Apply(s, res("x", check.OK), t0.Add(time.Minute)); len(ev) != 0 {
		t.Fatalf("recovery without a prior alert: got %v", kinds(ev))
	}
	p.Apply(s, res("x", check.Fail), t0.Add(2*time.Minute))
	p.Apply(s, res("x", check.Error), t0.Add(3*time.Minute)) // Error counts as failure
	ev := p.Apply(s, res("x", check.OK), t0.Add(4*time.Minute))
	if len(ev) != 1 || ev[0].Kind != Recovery {
		t.Fatalf("got %v, want recovery", kinds(ev))
	}
	if s.Checks["x"].Alerting || s.Checks["x"].ConsecutiveFails != 0 {
		t.Errorf("state not reset after recovery: %+v", s.Checks["x"])
	}
}

func TestReminder(t *testing.T) {
	p := Policy{FailAfter: 1, RepeatEvery: time.Hour}
	s := NewState()
	p.Apply(s, res("temp", check.Fail), t0)
	if ev := p.Apply(s, res("temp", check.Fail), t0.Add(59*time.Minute)); len(ev) != 0 {
		t.Fatalf("before RepeatEvery: got %v", kinds(ev))
	}
	ev := p.Apply(s, res("temp", check.Fail), t0.Add(61*time.Minute))
	if len(ev) != 1 || ev[0].Kind != Reminder {
		t.Fatalf("got %v, want reminder", kinds(ev))
	}
}

func TestRemovedChecksAreForgotten(t *testing.T) {
	p := Policy{FailAfter: 1}
	s := NewState()
	p.Apply(s, append(res("a", check.Fail), res("b", check.OK)...), t0)
	p.Apply(s, res("b", check.OK), t0.Add(time.Minute))
	if _, ok := s.Checks["a"]; ok {
		t.Fatal("state of a removed check was kept")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	s, err := Load(path)
	if err != nil || len(s.Checks) != 0 {
		t.Fatalf("missing file: %v %v", s, err)
	}
	p := Policy{FailAfter: 1}
	p.Apply(s, res("disk", check.Fail), t0)
	s.LastReportDate = "2026-11-29"
	if err := Save(path, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Checks["disk"].Alerting || got.LastReportDate != "2026-11-29" {
		t.Fatalf("round trip lost data: %+v", got)
	}
	// after a restart the alert is not repeated
	if ev := p.Apply(got, res("disk", check.Fail), t0.Add(time.Minute)); len(ev) != 0 {
		t.Fatalf("alert repeated after reload: %v", kinds(ev))
	}
}
