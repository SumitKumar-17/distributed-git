// Package sim is a small deterministic discrete-event simulator used by the
// Halyard research project to study scaling beyond what one 4 core machine can
// measure.
//
// EVERYTHING in this package is SIMULATION. No number it produces is a
// measurement of a real system. Service times and latencies are free
// parameters (see config.go and docs/simulation.md), optionally calibrated from
// real benchmark output in benchmarks/results.
//
// Time is a float64 number of milliseconds. All randomness comes from
// math/rand/v2 PCG generators seeded from a single user seed, so a run is a
// pure function of its parameters.
package sim
