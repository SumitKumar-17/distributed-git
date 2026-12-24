package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"time"
)

// loadPolicyThreshold is the 1 minute load average above which a run is
// exploratory (see markContention).
const loadPolicyThreshold = 4.0

// validateResult checks a result file against the schema and the benchmark
// policy. It returns hard problems (the file must not be used) and warnings.
// Missing data is an error: required meta keys must be present in the JSON,
// not merely zero after decoding.
func validateResult(raw []byte, allowPartial bool) (problems, warnings []string) {
	bad := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }
	warn := func(f string, a ...any) { warnings = append(warnings, fmt.Sprintf(f, a...)) }

	var generic map[string]json.RawMessage
	if err := json.Unmarshal(raw, &generic); err != nil {
		return []string{"not valid JSON: " + err.Error()}, nil
	}
	var r Result
	if err := json.Unmarshal(raw, &r); err != nil {
		return []string{"does not match the result schema: " + err.Error()}, nil
	}
	if r.SchemaVersion != schemaVersion {
		bad("schema_version is %d, this validator understands %d", r.SchemaVersion, schemaVersion)
	}
	if r.Name == "" {
		bad("name is empty")
	}
	for _, f := range []struct{ k, v string }{{"started_at", r.StartedAt}, {"finished_at", r.FinishedAt}} {
		if _, err := time.Parse(time.RFC3339, f.v); err != nil {
			bad("%s is missing or not RFC 3339: %q", f.k, f.v)
		}
	}

	var meta map[string]json.RawMessage
	if m, ok := generic["meta"]; !ok {
		bad("meta is missing")
	} else if err := json.Unmarshal(m, &meta); err != nil {
		bad("meta is not an object")
	}
	for _, k := range []string{"git_commit", "go_version", "git_version", "cpu_model", "kernel", "cpu_cores", "ram_total_mb",
		"loadavg_1m_at_start", "loadavg_1m_at_end", "exploratory_contended"} {
		if _, ok := meta[k]; !ok {
			bad("meta.%s is missing", k)
		}
	}
	m := r.Meta
	for k, v := range map[string]string{"git_commit": m.GitCommit, "go_version": m.GoVersion, "git_version": m.GitVersion, "cpu_model": m.CPUModel, "kernel": m.Kernel} {
		if strings.TrimSpace(v) == "" {
			bad("meta.%s is empty", k)
		}
	}
	if m.CPUCores <= 0 {
		bad("meta.cpu_cores is %d", m.CPUCores)
	}
	if m.RAMTotalMB <= 0 {
		bad("meta.ram_total_mb is %d", m.RAMTotalMB)
	}
	for k, v := range map[string]float64{"loadavg_1m_at_start": m.Load1, "loadavg_1m_at_end": m.Load1End} {
		if math.IsNaN(v) || v < 0 {
			bad("meta.%s is invalid (%v)", k, v)
		}
	}
	if m.Load1End == 0 && m.Load1 > 0 && !r.Partial {
		warn("loadavg_1m_at_end is 0 while the start load was %.2f", m.Load1)
	}
	want := m.Load1 > loadPolicyThreshold || m.Load1End > loadPolicyThreshold
	if m.Exploratory != want {
		bad("exploratory_contended is %v but load start %.2f and end %.2f imply %v (policy: exploratory iff either is above %g)", m.Exploratory, m.Load1, m.Load1End, want, loadPolicyThreshold)
	}
	if m.Exploratory && m.ExploratoryReason == "" {
		bad("exploratory_contended is true without exploratory_reason")
	}
	if m.GitDirty {
		warn("working tree was dirty at the benchmarked commit: %s", strings.Join(m.GitDirtyPaths, ", "))
	}
	if m.Exploratory {
		warn("EXPLORATORY: load average above %g, do not present these numbers as clean", loadPolicyThreshold)
	}

	if r.Partial {
		msg := "result is partial: " + r.PartialReason
		if allowPartial {
			warn("%s", msg)
		} else {
			bad("%s", msg)
		}
	}

	kinds := 0
	if r.GroupCommit != nil {
		kinds++
		gc := r.GroupCommit
		if len(gc.Series) == 0 {
			bad("group_commit has no series")
		}
		for _, s := range gc.Series {
			if len(s.Points) != len(gc.Writers) {
				bad("series %q has %d points for %d writer counts", s.Label, len(s.Points), len(gc.Writers))
			}
			for _, p := range s.Points {
				switch {
				case p.Skipped != "":
					if allowPartial {
						warn("series %q W=%d skipped: %s", s.Label, p.Writers, p.Skipped)
					} else {
						bad("series %q W=%d skipped: %s", s.Label, p.Writers, p.Skipped)
					}
				case len(p.Reps) == 0:
					bad("series %q W=%d has no repetitions", s.Label, p.Writers)
				default:
					if st, ok := p.Summary["pushes_per_s"]; !ok || st.N == 0 {
						bad("series %q W=%d has no pushes_per_s summary", s.Label, p.Writers)
					}
					if st := p.Summary["push_failures"]; st.Max > 0 {
						warn("series %q W=%d had up to %.0f failed pushes in a repetition", s.Label, p.Writers, st.Max)
					}
				}
			}
		}
	}
	if r.Scaling != nil {
		kinds++
		if len(r.Scaling.Series) == 0 {
			bad("scaling has no series")
		}
		for _, s := range r.Scaling.Series {
			for _, p := range s.Points {
				switch {
				case p.Skipped != "":
					bad("scaling series %q R=%d skipped: %s", s.System.ID, p.Replicas, p.Skipped)
				case len(p.Reps) == 0:
					bad("scaling series %q R=%d has no repetitions", s.System.ID, p.Replicas)
				}
			}
		}
	}
	if r.GroupCommit == nil && r.Scaling == nil {
		kinds++
		if len(r.Runs) == 0 {
			bad("no runs")
		}
		for _, run := range r.Runs {
			switch {
			case run.Skipped != "":
				warn("run %s/%s skipped: %s", run.Workload, run.System, run.Skipped)
			case len(run.Reps) == 0:
				bad("run %s/%s has no repetitions", run.Workload, run.System)
			case run.Failures > 0:
				warn("run %s/%s had %d failures", run.Workload, run.System, run.Failures)
			}
		}
		if r.Scenarios.Compaction.Status == "failed" {
			bad("compaction scenario failed: %s", r.Scenarios.Compaction.Reason)
		}
		if len(r.Scenarios.WAL) == 0 && len(r.Scenarios.Recovery) == 0 && len(r.Scenarios.Replication) == 0 {
			warn("no scenarios in the result (run with -skip-scenarios?)")
		}
	}
	return
}

// validateMain implements -validate. Exit codes: 0 valid, 1 invalid, 2 unreadable.
func validateMain(path string, allowPartial bool) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "validate:", err)
		return 2
	}
	problems, warnings := validateResult(raw, allowPartial)
	for _, w := range warnings {
		fmt.Printf("%s: warning: %s\n", path, w)
	}
	for _, p := range problems {
		fmt.Printf("%s: INVALID: %s\n", path, p)
	}
	if len(problems) > 0 {
		return 1
	}
	fmt.Printf("%s: ok\n", path)
	return 0
}
