package model

import (
	"fmt"
	"strings"
)

func keyName(k Key) string {
	switch k.kind() {
	case kindPk:
		return fmt.Sprintf("pack(P%d.a%d)", int(k)/2+1, int(k)%2)
	case kindE:
		p, id, a := k.push()
		return fmt.Sprintf("entry(P%d.id%d.a%d)", p+1, id, a)
	case kindCPk:
		f, t, n := k.span()
		return fmt.Sprintf("cpack[%d,%d]#%d", f, t, n)
	}
	f, t, n := k.span()
	return fmt.Sprintf("centry[%d,%d]#%d", f, t, n)
}

func b2i(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

func setName(s Set) string {
	var parts []string
	for _, k := range s.keys() {
		parts = append(parts, keyName(k))
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func refsName(r [MaxRefs]uint8, n int) string {
	var parts []string
	for i := 0; i < n; i++ {
		parts = append(parts, fmt.Sprintf("r%d=%d", i+1, r[i]))
	}
	return strings.Join(parts, ",")
}

func ptrsName(n uint8, a *[MaxSeq]Ptr) string {
	var parts []string
	for i := 0; i < int(n); i++ {
		p := a[i]
		parts = append(parts, fmt.Sprintf("[%d,%d]%s", p.From, p.To, keyName(p.Key)))
	}
	return strings.Join(parts, " ")
}

func (c *Config) describeAct(s *State, a Act) string {
	p := func() string { return fmt.Sprintf("P%d", a.A+1) }
	switch a.Kind {
	case aStart:
		ps := s.Ps[a.A]
		_ = ps
		return fmt.Sprintf("client %s starts: ref r%d, expects old=%d, new=%d", p(), a.B+1, a.C/10, a.C%10)
	case aUpPack:
		return fmt.Sprintf("client %s uploads its pack", p())
	case aUpEntry:
		return fmt.Sprintf("client %s uploads WAL entry id%d.a%d (staged)", p(), s.Ps[a.A].K, s.Ps[a.A].A)
	case aReadIdx:
		return fmt.Sprintf("client %s reads the index and validates old refs (or finds a duplicate)", p())
	case aCas:
		return fmt.Sprintf("client %s attempts the index CAS", p())
	case aAck:
		return fmt.Sprintf("client %s receives the acknowledgement", p())
	case aCrash:
		return fmt.Sprintf("client %s crashes or loses the acknowledgement", p())
	case aRetrySame:
		return fmt.Sprintf("client %s retries with the SAME entry id (attempt %d)", p(), s.Ps[a.A].A+b2i(c.FreshKeys))
	case aRetryNew:
		return fmt.Sprintf("client %s retries with a NEW entry id (attempt %d)", p(), s.Ps[a.A].A+b2i(c.FreshKeys))
	case aCPlan:
		return fmt.Sprintf("compactor C%d plans merging pointers %d..%d (1-based positions)", a.A+1, a.B, a.C)
	case aCPack:
		return fmt.Sprintf("compactor C%d uploads the merged pack", a.A+1)
	case aCEnt:
		return fmt.Sprintf("compactor C%d uploads the compaction entry", a.A+1)
	case aCCas:
		return fmt.Sprintf("compactor C%d does the replace CAS on the index", a.A+1)
	case aCCrash:
		return fmt.Sprintf("compactor C%d crashes", a.A+1)
	case aGScan:
		return "collector scans: lists objects, fixes what it will delete"
	case aGDelE:
		return fmt.Sprintf("collector deletes entry %s", keyName(Key(a.A)))
	case aGDelP:
		return fmt.Sprintf("collector deletes pack %s", keyName(Key(a.A)))
	case aGEnd:
		return "collector run ends"
	case aGDelAny:
		return fmt.Sprintf("MUTANT collector deletes %s", keyName(Key(a.A)))
	case aRRead:
		return fmt.Sprintf("replica R%d reads the index (snapshot)", a.A+1)
	case aRApply:
		return fmt.Sprintf("replica R%d applies the next pointer of its snapshot (or drops it)", a.A+1)
	case aExpire:
		return fmt.Sprintf("client %s passes its publish deadline (may only crash now)", p())
	case aCExpire:
		return fmt.Sprintf("compactor C%d passes its publish deadline (may only crash now)", a.A+1)
	case aRRebuild:
		return fmt.Sprintf("replica R%d rebuilds from scratch", a.A+1)
	}
	return "?"
}

func clientSt(st uint8) string {
	return [...]string{"idle", "begin", "packed", "staged", "read", "published", "acked", "rejected", "unknown"}[st]
}

func describeState(c *Config, s *State) string {
	var b strings.Builder
	ix := &s.Idx
	fmt.Fprintf(&b, "    index: ver=%d last_seq=%d frontier=%d refs{%s}\n", ix.Ver, ix.Last, ix.Front, refsName(ix.Refs, c.NRefs))
	fmt.Fprintf(&b, "           pointers: %s\n", ptrsName(ix.N, &ix.Ents))
	var rec []string
	for i := 0; i < int(ix.NRec); i++ {
		rec = append(rec, keyName(ix.Recent[i]))
	}
	fmt.Fprintf(&b, "           recent_ids: %s\n", strings.Join(rec, " "))
	var h []string
	for i := 0; i < int(s.NHist); i++ {
		x := s.Hist[i]
		h = append(h, fmt.Sprintf("#%d P%d.id%d r%d:%d->%d", i+1, x.P+1, x.K, x.Ref+1, x.Old, x.New))
	}
	fmt.Fprintf(&b, "    published history: %s\n", strings.Join(h, "; "))
	fmt.Fprintf(&b, "    replay of history: refs{%s}\n", refsName(s.replayTo(int(s.NHist)), c.NRefs))
	fmt.Fprintf(&b, "    objects: %s\n", setName(s.Objs))
	for p := 0; p < c.NP; p++ {
		x := s.Ps[p]
		if x.St != stIdle {
			fmt.Fprintf(&b, "    client P%d: %s (r%d %d->%d, id%d)\n", p+1, clientSt(x.St), x.Ref+1, x.Old, x.New, x.K)
		}
	}
	for r := 0; r < c.NR; r++ {
		x := s.Reps[r]
		fmt.Fprintf(&b, "    replica R%d: applied_seq=%d refs{%s}; history prefix replay refs{%s}\n", r+1, x.Applied, refsName(x.Refs, c.NRefs), refsName(s.replayTo(int(x.Applied)), c.NRefs))
	}
	return b.String()
}
