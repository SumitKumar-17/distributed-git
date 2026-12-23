// Command hsim runs the Halyard discrete-event simulations.
//
// Everything it prints or writes is SIMULATION output. See docs/simulation.md.
//
//	hsim config                       print the default configuration (JSON)
//	hsim calibrate [-out file]        extract service times from benchmarks/results
//	hsim validate                     compare the model with small scale measurements
//	hsim run [-only name] [-quick]    run the parameter sweeps, write CSV, JSON and SVG
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SumitKumar-17/distributed-git/simulation/exp"
	"github.com/SumitKumar-17/distributed-git/simulation/sim"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "config":
		err = cmdConfig(os.Args[2:])
	case "calibrate":
		err = cmdCalibrate(os.Args[2:])
	case "validate":
		err = cmdValidate(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hsim:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: hsim config | calibrate | validate | run   (all output is SIMULATION)")
	os.Exit(2)
}

type common struct {
	configPath, resultsDir, fallback string
}

func (c *common) flags(fs *flag.FlagSet) {
	fs.StringVar(&c.configPath, "config", "", "JSON config (default: built-in defaults)")
	fs.StringVar(&c.resultsDir, "bench-results", "benchmarks/results", "directory of real benchmark JSON used for calibration")
	fs.StringVar(&c.fallback, "calibration", "", "use exactly this file (a benchmark result or a calibration snapshot); default: newest result in -bench-results, else the pinned snapshot")
}

const pinned = "simulation/calibration/quick-20261223T061527Z.json"

func (c *common) load() (*sim.Calibration, error) {
	if c.fallback != "" {
		return sim.LoadCalibrationFile(c.fallback)
	}
	return sim.LoadCalibration(c.resultsDir, pinned)
}

func cmdConfig(args []string) error {
	b, err := sim.MarshalConfig(sim.DefaultConfig())
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(b)
	return err
}

func cmdCalibrate(args []string) error {
	var c common
	fs := flag.NewFlagSet("calibrate", flag.ExitOnError)
	c.flags(fs)
	out := fs.String("out", "", "write the calibration JSON here")
	fs.Parse(args)
	cal, err := c.load()
	if err != nil {
		return err
	}
	if *out != "" {
		return sim.SaveCalibration(*out, cal)
	}
	return sim.SaveCalibration("/dev/stdout", cal)
}

func cmdValidate(args []string) error {
	var c common
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	c.flags(fs)
	out := fs.String("out", "simulation/results", "output directory")
	seed := fs.Uint64("seed", 1, "seed")
	fs.Parse(args)
	cal, err := c.load()
	if err != nil {
		return err
	}
	rows := sim.Validate(cal, *seed)
	printValidation(cal, rows)
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	t := &exp.Table{Name: "validation", Cols: []string{"group", "case", "metric", "kind", "measured", "predicted", "error_pct", "note"}}
	for _, r := range rows {
		t.Add(r.Group, r.Case, r.Metric, r.Kind, r.Measured, r.Predicted, r.ErrPct, r.Note)
	}
	if err := exp.Write(*out, &exp.Output{Tables: []*exp.Table{t}}); err != nil {
		return err
	}
	return exp.WriteJSON(filepath.Join(*out, "validation.json"), map[string]any{"label": "SIMULATION validation against small scale measurements", "calibration": cal, "rows": rows}, nil)
}

func printValidation(cal *sim.Calibration, rows []sim.ValidationRow) {
	fmt.Printf("SIMULATION validation against %s (commit %s, dirty=%v, load average at start %.1f)\n", cal.Source, short(cal.GitCommit), cal.GitDirty, cal.LoadAvgStart)
	if cal.Scaling == nil {
		fmt.Println("no replica scaling study (R = 1..8) found in the benchmark results: scaling rows are absent")
	} else {
		fmt.Println("replica scaling study:", cal.Scaling.Source)
	}
	for _, r := range rows {
		fmt.Printf("%-16s %-11s %-52s %-26s measured %10.2f predicted %10.2f error %+6.1f%%\n", r.Group, r.Kind, r.Case, r.Metric, r.Measured, r.Predicted, r.ErrPct)
	}
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func cmdRun(args []string) error {
	var c common
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	c.flags(fs)
	out := fs.String("out", "simulation/results", "output directory")
	only := fs.String("only", "", "comma separated substrings of experiment names")
	quick := fs.Bool("quick", false, "10x fewer samples (smoke test)")
	useCal := fs.Bool("calibrate", false, "override the replica clone service time from benchmark results")
	local := fs.Bool("calibrate-local", false, "also override the per-push local CPU cost with the measured baseline push (an upper bound: includes the git client on a loaded host)")
	seed := fs.Uint64("seed", 0, "override the seed in the config")
	fs.Parse(args)
	cfg, err := sim.LoadConfig(c.configPath)
	if err != nil {
		return err
	}
	if *seed != 0 {
		cfg.Seed = *seed
	}
	meta := map[string]any{"label": "SIMULATION output, not measurements", "seed": cfg.Seed, "quick": *quick}
	if *useCal || *local {
		cal, err := c.load()
		if err != nil {
			return err
		}
		meta["calibration"] = cal
		notes := cal.Apply(&cfg, *local)
		meta["calibration_overrides"] = notes
		for _, n := range notes {
			fmt.Println("calibrated:", n)
		}
	}
	meta["config"] = cfg
	r := &exp.Runner{Cfg: cfg, Quick: *quick}
	var tables []*exp.Table
	for _, e := range exp.All() {
		if *only != "" && !match(e.Name, *only) {
			continue
		}
		t0 := time.Now()
		o, err := e.Run(r)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		if err := exp.Write(*out, o); err != nil {
			return err
		}
		tables = append(tables, o.Tables...)
		fmt.Printf("%-22s %2d tables %2d charts  %.1fs\n", e.Name, len(o.Tables), len(o.Charts), time.Since(t0).Seconds())
	}
	return exp.WriteJSON(filepath.Join(*out, "results.json"), meta, tables)
}

func match(name, list string) bool {
	for _, s := range strings.Split(list, ",") {
		if s != "" && strings.Contains(name, s) {
			return true
		}
	}
	return false
}
