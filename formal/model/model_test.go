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
		"noCAS":      func(c *Config) { c.CasOn = false; c.MaxCmp = 0 },
		"noCheck":    func(c *Config) { c.CheckOn = false; c.MaxCmp = 0 },
		"noAdjacent": func(c *Config) { c.AdjOn = false; c.NP = 3; c.NC = 2; c.MaxCmp = 2; c.NR = 0; c.MaxGC = 0 },
		"gcUnsafe":   func(c *Config) { c.GcUnsafe = true; c.MaxCmp = 0 },
		"dropIdx":    func(c *Config) { c.CompactRefs = "dropIdx"; c.MaxCmp = 1; c.NRefs = 2 },
		"dropEntry":  func(c *Config) { c.CompactRefs = "dropEntry"; c.MaxCmp = 1; c.NRefs = 2 },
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
