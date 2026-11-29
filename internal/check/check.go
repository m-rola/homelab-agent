// Package check contains the individual health checks. Each check is small, has no state
// and reports a Result; deciding when a failure becomes an alert is the alert package's job.
package check

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Status is the outcome of one run of a check.
type Status string

const (
	OK   Status = "ok"
	Fail Status = "fail"
	// Error means the check itself could not run (missing file, API down). It counts as a failure
	// for alerting, but the message says the check broke, not the thing it watches.
	Error Status = "error"
)

// Result is what a check reports.
type Result struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Status  Status    `json:"status"`
	Summary string    `json:"summary"`
	At      time.Time `json:"at"`
}

// Failed reports whether the result should count towards an alert.
func (r Result) Failed() bool { return r.Status != OK }

// Check is one thing the agent watches.
type Check interface {
	ID() string   // stable key for alert state, e.g. "disk:/"
	Name() string // human label used in messages
	Run(ctx context.Context) Result
}

func ok(c Check, format string, args ...any) Result {
	return Result{ID: c.ID(), Name: c.Name(), Status: OK, Summary: fmt.Sprintf(format, args...)}
}

func fail(c Check, format string, args ...any) Result {
	return Result{ID: c.ID(), Name: c.Name(), Status: Fail, Summary: fmt.Sprintf(format, args...)}
}

func broken(c Check, err error) Result {
	return Result{ID: c.ID(), Name: c.Name(), Status: Error, Summary: "check failed: " + err.Error()}
}

// RunAll runs the checks concurrently, each with its own timeout, and returns results sorted by ID.
func RunAll(ctx context.Context, checks []Check, timeout time.Duration, now func() time.Time) []Result {
	results := make([]Result, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func(i int, c Check) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			done := make(chan Result, 1)
			go func() { done <- c.Run(cctx) }()
			select {
			case r := <-done:
				results[i] = r
			case <-cctx.Done():
				results[i] = broken(c, fmt.Errorf("timed out after %s", timeout))
			}
			results[i].At = now()
		}(i, c)
	}
	wg.Wait()
	sort.Slice(results, func(a, b int) bool { return results[a].ID < results[b].ID })
	return results
}
