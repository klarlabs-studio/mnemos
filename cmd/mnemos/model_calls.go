package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/modelcall"
)

const (
	envLogModelCalls = "MNEMOS_LOG_MODEL_CALLS"
	// enoughCalls is how many a caller needs before its share of given-up calls
	// says something.
	enoughCalls = 10
)

// recordModelCalls records this run's model calls, unless switched off.
func recordModelCalls() {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envLogModelCalls))) {
	case "off", "false", "0", "no":
		return
	}
	modelcall.Install(modelcall.DefaultPath())
}

// probeModelCalls reports the last day's calls by caller, and warns where a
// quarter of them were given up. It is absent while there are none, and says so
// where there is no log.
func probeModelCalls(now time.Time) (healthCheck, bool) {
	path := modelcall.DefaultPath()
	if path == "" {
		return healthCheck{Name: "model calls", Status: "skipped", Detail: "no log: neither XDG_STATE_HOME nor HOME names an absolute folder"}, true
	}
	counts := modelcall.Summary(path, now.Add(-24*time.Hour), now)
	if len(counts) == 0 {
		return healthCheck{}, false
	}
	status := "ok"
	var parts []string
	for _, caller := range slices.Sorted(maps.Keys(counts)) {
		c := counts[caller]
		part := fmt.Sprintf("%s %d", printable(caller), c.Calls)
		var ends []string
		for _, e := range []struct {
			n    int
			name string
		}{{c.GaveUp(), "gave up"}, {c.Refused, "refused"}, {c.Failed, "failed"}, {c.Unreachable, "unreachable"}} {
			if e.n > 0 {
				ends = append(ends, fmt.Sprintf("%d %s", e.n, e.name))
			}
		}
		if len(ends) > 0 {
			part += " (" + strings.Join(ends, ", ") + ")"
		}
		parts = append(parts, part)
		if c.Calls >= enoughCalls && 4*c.GaveUp() >= c.Calls {
			status = "warn"
		}
	}
	return healthCheck{Name: "model calls", Status: status, Detail: "last 24 hours: " + strings.Join(parts, "; ")}, true
}
