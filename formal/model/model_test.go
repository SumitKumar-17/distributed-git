package model

import "testing"

func small() Config {
	c := Faithful(2, 1, 1)
	c.NV, c.NRefs, c.MaxK, c.Win = 1, 1, 0, 4
	c.MaxStates = 400000
	return c
}

func TestFaithfulHolds(t *testing.T) {
	c := small()
	c.MaxCmp, c.MaxGC = 1, 1
	r := Run(c)
	t.Log(r)
	if r.Violation != "" || !r.Complete {
		t.Fatalf("%v\n%s", r.String(), FormatTrace(&c, r.Trace))
	}
}

func TestMutants(t *testing.T) {
	muts := map[string]func(*Config){
		"noCAS":   func(c *Config) { c.CasOn = false; c.MaxCmp = 0 },
		"noCheck": func(c *Config) { c.CheckOn = false; c.MaxCmp = 0 },
		"noAdjacent": func(c *Config) {
			c.AdjOn = false
			c.NP = 3
			c.NC = 2
			c.MaxCmp = 2
			c.NR = 0
			c.MaxGC = 0
		},
		"gcUnsafe":  func(c *Config) { c.GcUnsafe = true; c.MaxCmp = 0 },
		"dropIdx":   func(c *Config) { c.CompactRefs = "dropIdx"; c.MaxCmp = 1; c.NRefs = 2 },
		"dropEntry": func(c *Config) { c.CompactRefs = "dropEntry"; c.MaxCmp = 1; c.NRefs = 2 },
	}
	for name, f := range muts {
		c := small()
		f(&c)
		c.Name = name
		c.MaxStates = 2000000
		r := Run(c)
		t.Log(r)
		if r.Violation == "" {
			t.Errorf("mutant %s not caught", name)
			continue
		}
		t.Logf("\n%s", FormatTrace(&c, r.Trace))
	}
}

func weak() Config {
	c := Faithful(2, 1, 1)
	c.NRefs, c.NV, c.MaxK, c.MaxCmp, c.MaxGC, c.Win = 1, 1, 1, 1, 1, 4
	c.MaxStates = 6000000
	return c
}

// The weak spots of docs/formal-verification.md. Each of these must violate
// its invariant, with the shortest trace printed under -v.
func TestWeakSpotsViolate(t *testing.T) {
	cases := []struct {
		name string
		want string
		f    func(*Config)
	}{
		{"retention shorter than push", "NoDangling", func(c *Config) { c.RetSafe = false; c.NR, c.MaxCmp = 0, 0 }},
		{"Collect deletes from a stale scan, retry rewrites the key", "GcNeverDeletesProtected", func(c *Config) { c.GcSnapshot = true; c.NR = 0 }},
		{"stale scan with the deadline but deterministic keys", "GcNeverDeletesProtected", func(c *Config) { c.RetSafe, c.GcSnapshot, c.Deadline = false, true, true; c.NR = 0 }},
		{"attempt keys without a deadline", "GcNeverDeletesProtected", func(c *Config) { c.RetSafe, c.GcSnapshot, c.FreshKeys = false, true, true; c.NR = 0 }},
		{"recent_ids window 2 (ABA)", "IdemPerId", func(c *Config) {
			c.NP, c.NC, c.NR, c.NV, c.NRefs, c.MaxK, c.MaxCmp, c.MaxGC, c.Win = 3, 1, 0, 2, 1, 0, 1, 0, 2
		}},
	}
	for _, x := range cases {
		c := weak()
		x.f(&c)
		c.Name = x.name
		r := Run(c)
		t.Log(r)
		if r.Violation != x.want {
			t.Errorf("%s: want %s, got %q (complete=%v)", x.name, x.want, r.Violation, r.Complete)
			continue
		}
		t.Logf("\n%s", FormatTrace(&c, r.Trace))
	}
}

// The fix: attempt keys plus a publish deadline. The collector deletes from a
// stale scan and nothing is assumed about in-flight attempts. Passing here
// while the same bounds with FreshKeys or Deadline off fail (above) is the
// evidence for the garbage collection argument in docs/protocol.md.
func TestFixedHolds(t *testing.T) {
	c := Fixed(2, 1, 0)
	c.NRefs, c.NV, c.MaxK, c.MaxCmp, c.MaxGC, c.Win = 1, 1, 0, 1, 1, 4
	c.MaxStates = 3000000
	r := Run(c)
	t.Log(r)
	if r.Violation != "" || !r.Complete {
		t.Fatalf("%v\n%s", r.String(), FormatTrace(&c, r.Trace))
	}
}

func TestFixedHoldsWithNewIdRetries(t *testing.T) {
	if testing.Short() {
		t.Skip("about a million states")
	}
	c := Fixed(2, 1, 0)
	c.NRefs, c.NV, c.MaxK, c.MaxCmp, c.MaxGC, c.Win = 1, 1, 1, 1, 1, 4
	c.MaxStates = 3000000
	r := Run(c)
	t.Log(r)
	if r.Violation != "" || !r.Complete {
		t.Fatalf("%v\n%s", r.String(), FormatTrace(&c, r.Trace))
	}
}
