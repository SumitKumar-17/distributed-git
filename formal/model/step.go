package model

// Action kinds (for traces).
const (
	aStart = iota
	aUpPack
	aUpEntry
	aReadIdx
	aCas
	aAck
	aCrash
	aRetrySame
	aRetryNew
	aCPlan
	aCPack
	aCEnt
	aCCas
	aCCrash
	aGScan
	aGDelE
	aGDelP
	aGEnd
	aGDelAny
	aRRead
	aRApply
	aRRebuild
)

// Act identifies one transition.
type Act struct {
	Kind    uint8
	A, B, C int
}

// emitFn receives a successor and, if the transition itself violates an
// action property, its name.
type emitFn func(a Act, ns State, bad string)

func initial(c *Config) State {
	return State{}
}

func trim(c *Config, ix *Index) {
	if int(ix.NRec) > c.Win {
		d := int(ix.NRec) - c.Win
		copy(ix.Recent[:], ix.Recent[d:ix.NRec])
		for i := int(ix.NRec) - d; i < int(ix.NRec); i++ {
			ix.Recent[i] = 0
		}
		ix.NRec = uint8(c.Win)
	}
}

func (c *Config) pubIdx(ob *Index, cur *Index, p int, ps *Push) Index {
	n := *ob
	n.Ver = cur.Ver + 1
	n.Last = ob.Last + 1
	n.Ents[n.N] = Ptr{From: n.Last, To: n.Last, Key: entKey(p, int(ps.K))}
	n.N++
	n.Refs[ps.Ref] = ps.New
	n.Recent[n.NRec] = entKey(p, int(ps.K))
	n.NRec++
	trim(c, &n)
	return n
}

func (c *Config) inFlight(s *State, k Key) bool {
	switch k.kind() {
	case kindPk:
		st := s.Ps[int(k)].St
		return st == stPacked || st == stStaged || st == stRead
	case kindCPk:
		f, t := k.span()
		for i := 0; i < c.NC; i++ {
			cp := &s.Cps[i]
			if (cp.St == cPacked || cp.St == cStaged) && int(cp.From) == f && int(cp.To) == t {
				return true
			}
		}
		return false
	}
	if k.kind() == kindE {
		p, id := k.push()
		st := s.Ps[p].St
		return (st == stStaged || st == stRead) && int(s.Ps[p].K) == id
	}
	f, t := k.span()
	for i := 0; i < c.NC; i++ {
		cp := &s.Cps[i]
		if cp.St == cStaged && int(cp.From) == f && int(cp.To) == t {
			return true
		}
	}
	return false
}

func (c *Config) entryRefsAfter(s *State, k Key) [MaxRefs]uint8 {
	if c.CompactRefs == "dropEntry" {
		return [MaxRefs]uint8{}
	}
	_, t := k.span()
	return s.replayTo(t)
}

// Succ enumerates every successor of s.
func (c *Config) Succ(s *State, emit emitFn) {
	// ---- clients ----
	for p := 0; p < c.NP; p++ {
		ps := &s.Ps[p]
		switch ps.St {
		case stIdle:
			if p == 0 || s.Ps[p-1].St != stIdle {
				for r := 0; r < c.NRefs; r++ {
					for o := 0; o <= c.NV; o++ {
						for n := 0; n <= c.NV; n++ {
							if o == n {
								continue
							}
							ns := *s
							ns.Ps[p] = Push{St: stBegin, Ref: uint8(r), Old: uint8(o), New: uint8(n)}
							ns.Started++
							emit(Act{Kind: aStart, A: p, B: r, C: o*10 + n}, ns, "")
						}
					}
				}
			}
		case stBegin:
			ns := *s
			ns.Objs.add(pkKey(p))
			c.reput(&ns, pkKey(p))
			ns.Ps[p].St = stPacked
			emit(Act{Kind: aUpPack, A: p}, ns, "")
		case stPacked:
			ns := *s
			e := entKey(p, int(ps.K))
			ns.Objs.add(e)
			c.reput(&ns, e)
			ns.Ps[p].St = stStaged
			emit(Act{Kind: aUpEntry, A: p}, ns, "")
		case stStaged:
			e := entKey(p, int(ps.K))
			cur := int(s.Idx.Refs[ps.Ref])
			switch {
			case s.Idx.hasID(e):
				ns := *s
				ns.Ps[p].St, ns.Ps[p].Way = stPublished, wayDup
				emit(Act{Kind: aReadIdx, A: p}, ns, "")
			case c.CheckOn && cur != int(ps.Old):
				ns := *s
				if c.AckAlready && ps.New != 0 && cur == int(ps.New) {
					ns.Ps[p].St, ns.Ps[p].Way = stPublished, wayAlready
				} else {
					ns.Ps[p].St = stRejected
				}
				emit(Act{Kind: aReadIdx, A: p}, ns, "")
			default:
				ns := *s
				ns.Ps[p].St = stRead
				ns.Ps[p].Obs = s.Idx
				emit(Act{Kind: aReadIdx, A: p}, ns, "")
			}
		case stRead:
			if !c.CasOn || s.Idx.Ver == ps.Obs.Ver {
				if int(s.NHist) < MaxSeq && ps.Obs.Last < MaxSeq-1 && int(ps.Obs.N) < MaxSeq {
					ns := *s
					ns.Idx = c.pubIdx(&ps.Obs, &s.Idx, p, ps)
					ns.Hist[ns.NHist] = Hist{P: uint8(p), K: ps.K, Ref: ps.Ref, Old: ps.Old, New: ps.New}
					ns.NHist++
					ns.Ps[p].St, ns.Ps[p].Way, ns.Ps[p].Obs = stPublished, wayCas, Index{}
					emit(Act{Kind: aCas, A: p}, ns, "")
				}
			} else {
				ns := *s
				ns.Ps[p].St, ns.Ps[p].Obs = stStaged, Index{}
				emit(Act{Kind: aCas, A: p}, ns, "")
			}
		case stPublished:
			ns := *s
			ns.Ps[p].St = stAcked
			emit(Act{Kind: aAck, A: p}, ns, "")
		}
		if ps.St >= stBegin && ps.St <= stPublished {
			ns := *s
			ns.Ps[p].St, ns.Ps[p].Obs = stUnknown, Index{}
			emit(Act{Kind: aCrash, A: p}, ns, "")
		}
		if ps.St == stUnknown {
			ns := *s
			ns.Ps[p].St, ns.Ps[p].Way = stBegin, wayNone
			emit(Act{Kind: aRetrySame, A: p}, ns, "")
			if int(ps.K) < c.MaxK {
				ns := *s
				ns.Ps[p].St, ns.Ps[p].Way, ns.Ps[p].K = stBegin, wayNone, ps.K+1
				emit(Act{Kind: aRetryNew, A: p}, ns, "")
			}
		}
	}

	// ---- compactors ----
	for ci := 0; ci < c.NC; ci++ {
		cp := &s.Cps[ci]
		switch cp.St {
		case cIdle:
			if int(s.NCmp) < c.MaxCmp {
				n := int(s.Idx.N)
				for i := 1; i <= n; i++ {
					for j := i + 1; j <= n; j++ {
						ok := true
						for q := 1; q <= j; q++ {
							if !s.Objs.has(s.Idx.Ents[q-1].Key) {
								ok = false
							}
						}
						if !ok {
							continue
						}
						ns := *s
						g := Cmp{St: cPlanned, Pi: uint8(i), From: s.Idx.Ents[i-1].From, To: s.Idx.Ents[j-1].To}
						g.N = uint8(j - i + 1)
						copy(g.Grp[:], s.Idx.Ents[i-1:j])
						ns.Cps[ci] = g
						ns.NCmp++
						emit(Act{Kind: aCPlan, A: ci, B: i, C: j}, ns, "")
					}
				}
			}
		case cPlanned:
			ns := *s
			ns.Objs.add(cpkKey(int(cp.From), int(cp.To)))
			c.reput(&ns, cpkKey(int(cp.From), int(cp.To)))
			ns.Cps[ci].St = cPacked
			emit(Act{Kind: aCPack, A: ci}, ns, "")
		case cPacked:
			ns := *s
			e := ceKey(int(cp.From), int(cp.To))
			ns.Objs.add(e)
			c.reput(&ns, e)
			ns.Cps[ci].St = cStaged
			emit(Act{Kind: aCEnt, A: ci}, ns, "")
		case cStaged:
			ns := *s
			ix := &s.Idx
			n := int(cp.N)
			pos := int(cp.Pi)
			if c.AdjOn {
				pos = 0
				for k := 1; k <= int(ix.N); k++ {
					if ix.Ents[k-1].Key == cp.Grp[0].Key {
						pos = k
						break
					}
				}
			}
			ok := pos >= 1 && pos+n-1 <= int(ix.N)
			if ok && c.AdjOn {
				for q := 0; q < n; q++ {
					if ix.Ents[pos+q-1].Key != cp.Grp[q].Key {
						ok = false
					}
				}
			}
			if ok {
				var ents [MaxSeq]Ptr
				m := 0
				for k := 0; k < pos-1; k++ {
					ents[m] = ix.Ents[k]
					m++
				}
				ents[m] = Ptr{From: cp.From, To: cp.To, Key: ceKey(int(cp.From), int(cp.To))}
				m++
				for k := pos - 1 + n; k < int(ix.N); k++ {
					ents[m] = ix.Ents[k]
					m++
				}
				ns.Idx.Ents, ns.Idx.N = ents, uint8(m)
				ns.Idx.Ver = ix.Ver + 1
				if cp.To > ix.Front {
					ns.Idx.Front = cp.To
				}
				if c.CompactRefs == "dropIdx" {
					ns.Idx.Refs = [MaxRefs]uint8{}
				}
			}
			ns.Cps[ci] = Cmp{}
			emit(Act{Kind: aCCas, A: ci}, ns, "")
		}
		if cp.St != cIdle {
			ns := *s
			ns.Cps[ci] = Cmp{}
			emit(Act{Kind: aCCrash, A: ci}, ns, "")
		}
	}

	// ---- collector ----
	objKeys := s.Objs.keys()
	if s.Gc.St == gIdle && int(s.NGC) < c.MaxGC {
		var live, livePk Set
		readable := true
		for i := 0; i < int(s.Idx.N); i++ {
			k := s.Idx.Ents[i].Key
			live.add(k)
			livePk.add(packOf(k))
			if !s.Objs.has(k) {
				readable = false
			}
		}
		if readable {
			var elig []Key
			for _, k := range objKeys {
				if !s.Idx.protected(k) && (!c.RetSafe || !c.inFlight(s, k)) {
					elig = append(elig, k)
				}
			}
			// X: any subset of the eligible objects is past its retention window.
			for mask := 0; mask < 1<<len(elig); mask++ {
				var x Set
				for i, k := range elig {
					if mask>>i&1 == 1 {
						x.add(k)
					}
				}
				var orphE, cand, retPk Set
				for _, k := range objKeys {
					if !k.isEntry() || live.has(k) {
						continue
					}
					if x.has(k) {
						orphE.add(k)
					} else {
						retPk.add(packOf(k))
					}
				}
				for _, k := range orphE.keys() {
					pk := packOf(k)
					if !livePk.has(pk) && !retPk.has(pk) && s.Objs.has(pk) && (c.GcSnapshot || x.has(pk)) {
						cand.add(pk)
					}
				}
				ns := *s
				ns.Gc = GC{St: gScanned, DE: orphE, DP: cand}
				ns.NGC++
				emit(Act{Kind: aGScan}, ns, "")
			}
		}
	}
	if s.Gc.St == gScanned {
		for _, k := range objKeys {
			if s.Gc.DE.has(k) && (c.GcSnapshot || !s.Idx.referenced(k)) {
				ns := *s
				ns.Objs.del(k)
				ns.Gc.DE.del(k)
				bad := ""
				if s.Idx.protected(k) {
					bad = "GcNeverDeletesProtected"
				}
				emit(Act{Kind: aGDelE, A: int(k)}, ns, bad)
			}
			if s.Gc.DE.empty() && s.Gc.DP.has(k) {
				referrer := false
				for _, e := range objKeys {
					if e.isEntry() && packOf(e) == k {
						referrer = true
					}
				}
				if c.GcSnapshot || (!referrer && !s.Idx.protected(k)) {
					ns := *s
					ns.Objs.del(k)
					ns.Gc.DP.del(k)
					bad := ""
					if s.Idx.protected(k) {
						bad = "GcNeverDeletesProtected"
					}
					emit(Act{Kind: aGDelP, A: int(k)}, ns, bad)
				}
			}
		}
		ns := *s
		ns.Gc = GC{}
		emit(Act{Kind: aGEnd}, ns, "")
	}
	if c.GcUnsafe {
		for _, k := range objKeys {
			ns := *s
			ns.Objs.del(k)
			bad := ""
			if s.Idx.protected(k) {
				bad = "GcNeverDeletesProtected"
			}
			emit(Act{Kind: aGDelAny, A: int(k)}, ns, bad)
		}
	}

	// ---- replicas ----
	for ri := 0; ri < c.NR; ri++ {
		r := &s.Reps[ri]
		if !r.Has && s.Idx.Last > r.Applied {
			ns := *s
			ns.Reps[ri].Has = true
			ns.Reps[ri].N = s.Idx.N
			ns.Reps[ri].Snap = s.Idx.Ents
			emit(Act{Kind: aRRead, A: ri}, ns, "")
		}
		if r.Has {
			ns := *s
			todo := -1
			for i := 0; i < int(r.N); i++ {
				if r.Snap[i].To > r.Applied {
					todo = i
					break
				}
			}
			switch {
			case todo < 0:
				ns.Reps[ri].Has, ns.Reps[ri].N, ns.Reps[ri].Snap = false, 0, [MaxSeq]Ptr{}
			case r.Snap[todo].From > r.Applied+1:
				ns.Reps[ri] = Rep{}
			case !(s.Objs.has(r.Snap[todo].Key) && s.Objs.has(packOf(r.Snap[todo].Key))):
				ns.Reps[ri].Has, ns.Reps[ri].N, ns.Reps[ri].Snap = false, 0, [MaxSeq]Ptr{}
			default:
				ptr := r.Snap[todo]
				ns.Reps[ri].Applied = ptr.To
				if ptr.Key.kind() == kindCE {
					ns.Reps[ri].Refs = c.entryRefsAfter(s, ptr.Key)
				} else {
					p, _ := ptr.Key.push()
					ns.Reps[ri].Refs[s.Ps[p].Ref] = s.Ps[p].New
				}
			}
			emit(Act{Kind: aRApply, A: ri}, ns, "")
		}
		if *r != (Rep{}) {
			ns := *s
			ns.Reps[ri] = Rep{}
			emit(Act{Kind: aRRebuild, A: ri}, ns, "")
		}
	}
}

// reput records that key was written again: a conditional collector drops its
// pending deletion of that key, the snapshot collector (the code) does not.
func (c *Config) reput(ns *State, k Key) {
	if !c.GcSnapshot {
		ns.Gc.DE.del(k)
		ns.Gc.DP.del(k)
	}
}
