// Package exp defines the parameter sweeps run by hsim. Each experiment
// returns tables (written as CSV and JSON) and charts (written as SVG).
// Everything is SIMULATION output.
package exp

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/SumitKumar-17/distributed-git/simulation/plot"
	"github.com/SumitKumar-17/distributed-git/simulation/sim"
)

// Table is a named grid of results.
type Table struct {
	Name string   `json:"name"`
	Cols []string `json:"columns"`
	Rows [][]any  `json:"rows"`
}

// Add appends a row.
func (t *Table) Add(v ...any) { t.Rows = append(t.Rows, v) }

func cell(v any) string {
	switch x := v.(type) {
	case float64:
		return strconv.FormatFloat(x, 'g', 6, 64)
	case int:
		return strconv.Itoa(x)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(v)
	}
}

// Output collects everything an experiment produces.
type Output struct {
	Tables []*Table
	Charts map[string]string // file name -> svg
}

func newOutput() *Output { return &Output{Charts: map[string]string{}} }

// Experiment is one named sweep.
type Experiment struct {
	Name string
	Run  func(r *Runner) (*Output, error)
}

// Runner carries the configuration through the experiments.
type Runner struct {
	Cfg   sim.Config
	Quick bool // smaller sample sizes for smoke tests
	Notes []string
}

// meas scales sample counts down in quick mode.
func (r *Runner) meas(n int) int {
	if r.Quick {
		return max(30, n/10)
	}
	return n
}

// All lists the experiments in run order.
func All() []Experiment {
	return []Experiment{
		{"tpc_vs_replicas", tpcVsReplicas},
		{"tpc_vs_latency", tpcVsLatency},
		{"tpc_distributions", tpcDistributions},
		{"tpc_offline", tpcOffline},
		{"wal_vs_put_latency", walVsPut},
		{"wal_vs_writers", walVsWriters},
		{"wal_vs_batch", walVsBatch},
		{"wal_vs_replicas", walVsReplicas},
		{"wal_conflicts", walConflicts},
		{"wal_routing", walRouting},
		{"compaction", compaction},
		{"reads_vs_replicas", readsVsReplicas},
		{"lag", lag},
	}
}

// Write stores tables as CSV, and charts as SVG, under dir.
func Write(dir string, out *Output) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, t := range out.Tables {
		f, err := os.Create(filepath.Join(dir, t.Name+".csv"))
		if err != nil {
			return err
		}
		w := csv.NewWriter(f)
		w.Write(t.Cols)
		for _, row := range t.Rows {
			rec := make([]string, len(row))
			for i, v := range row {
				rec[i] = cell(v)
			}
			w.Write(rec)
		}
		w.Flush()
		if err := w.Error(); err != nil {
			f.Close()
			return err
		}
		f.Close()
	}
	names := make([]string, 0, len(out.Charts))
	for n := range out.Charts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n+".svg"), []byte(out.Charts[n]), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// WriteJSON writes one JSON document with all tables and extra metadata.
func WriteJSON(path string, extra map[string]any, tables []*Table) error {
	doc := map[string]any{}
	for k, v := range extra {
		doc[k] = v
	}
	tm := map[string]*Table{}
	for _, t := range tables {
		tm[t.Name] = t
	}
	doc["tables"] = tm
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func f64s[T ~int | ~float64](xs []T) []float64 {
	o := make([]float64, len(xs))
	for i, x := range xs {
		o[i] = float64(x)
	}
	return o
}

func journal(parts ...string) string { return strings.Join(parts, " ") }

func fmtMs(v float64) string { return plot.FmtNum(v) + " ms" }
