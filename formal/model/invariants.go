package model

// Check evaluates the named invariant on s and reports whether it holds.
func (c *Config) holds(name string, s *State) bool {
	ix := &s.Idx
	switch name {
	case "RefsEqReplay":
		return int(s.NHist) == int(ix.Last) && ix.Refs == s.replayTo(int(s.NHist))
	case "Tiling":
		if ix.N == 0 {
			return ix.Last == 0
		}
		if ix.Ents[0].From != 1 || ix.Ents[ix.N-1].To != ix.Last {
			return false
		}
		for i := 0; i < int(ix.N); i++ {
			e := ix.Ents[i]
			if e.From > e.To {
				return false
			}
			if i > 0 && e.From != ix.Ents[i-1].To+1 {
				return false
			}
			if e.Key.kind() == kindE && e.From != e.To {
				return false
			}
		}
		return true
	case "FrontierOK":
		var m uint8
		for i := 0; i < int(ix.N); i++ {
			if ix.Ents[i].Key.kind() == kindCE && ix.Ents[i].To > m {
				m = ix.Ents[i].To
			}
		}
		return ix.Front == m
	case "NoLostUpdate":
		for i := 0; i < int(s.NHist); i++ {
			if s.Hist[i].Old != s.replayTo(i)[s.Hist[i].Ref] {
				return false
			}
		}
		return true
	case "AckedNotLost":
		for p := 0; p < c.NP; p++ {
			ps := &s.Ps[p]
			if ps.St != stPublished && ps.St != stAcked {
				continue
			}
			found := false
			switch ps.Way {
			case wayCas, wayDup:
				for i := 0; i < int(s.NHist) && i < int(ix.Last); i++ {
					if int(s.Hist[i].P) == p {
						found = true
					}
				}
			case wayAlready:
				for i := 0; i < int(s.NHist); i++ {
					if s.Hist[i].Ref == ps.Ref && s.Hist[i].New == ps.New {
						found = true
					}
				}
			default:
				found = true
			}
			if !found {
				return false
			}
		}
		return true
	case "ReplicasPrefix":
		for i := 0; i < c.NR; i++ {
			r := &s.Reps[i]
			if int(r.Applied) > int(s.NHist) || r.Refs != s.replayTo(int(r.Applied)) {
				return false
			}
		}
		return true
	case "NoDangling":
		for i := 0; i < int(ix.N); i++ {
			k := ix.Ents[i].Key
			if !s.Objs.has(k) || !s.Objs.has(packOf(k)) {
				return false
			}
		}
		return true
	case "IdemPerId":
		for i := 0; i < int(s.NHist); i++ {
			for j := i + 1; j < int(s.NHist); j++ {
				if s.Hist[i].P == s.Hist[j].P && s.Hist[i].K == s.Hist[j].K {
					return false
				}
			}
		}
		return true
	case "OncePerPush":
		for i := 0; i < int(s.NHist); i++ {
			for j := i + 1; j < int(s.NHist); j++ {
				if s.Hist[i].P == s.Hist[j].P {
					return false
				}
			}
		}
		return true
	case "GcNeverDeletesProtected":
		return true // an action property, checked on transitions in Succ
	}
	panic("unknown invariant " + name)
}
