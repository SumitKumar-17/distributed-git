package sim

import "math"

// serverFrac is the point inside a request's sampled latency at which the
// object store evaluates it (reads the index, checks the precondition). 0.5
// means the request reaches the server after half of its round trip.
const serverFrac = 0.5

func (w *walSim) xfer(bytes float64) float64 { return bytes / (w.p.Store.MBps * 1e3) } // ms

// stage uploads the pack and the WAL entry (parallel or sequential).
func (w *walSim) stage(req *walReq, next func()) {
	pack := w.p.Store.Put.Sample(w.rP) + w.xfer(req.size)
	entry := w.p.Store.Put.Sample(w.rP)
	d := entry + pack
	if w.p.ParallelStage {
		d = math.Max(pack, entry)
	}
	w.eng.After(d, next)
}

// enqueue hands a staged push to its node's publisher.
func (w *walSim) enqueue(req *walReq) {
	n := req.owner
	n.pending = append(n.pending, req)
	w.kick(n)
}

func (w *walSim) kick(n *walNode) {
	if len(n.pending) == 0 {
		return
	}
	if !w.p.LocalSerialize {
		// every push publishes on its own, concurrently
		batch := n.pending
		n.pending = nil
		for _, r := range batch {
			w.publish(n, []*walReq{r}, false)
		}
		return
	}
	if n.publishing {
		return
	}
	if w.p.BatchWindowMs > 0 && len(n.pending) < w.p.MaxBatch {
		if !n.timerSet {
			n.timerSet = true
			w.eng.After(w.p.BatchWindowMs, func() {
				n.timerSet = false
				if !n.publishing {
					w.startBatch(n)
				}
			})
		}
		return
	}
	w.startBatch(n)
}

func (w *walSim) startBatch(n *walNode) {
	if len(n.pending) == 0 || n.publishing {
		return
	}
	k := min(len(n.pending), w.p.MaxBatch)
	batch := append([]*walReq(nil), n.pending[:k]...)
	n.pending = n.pending[k:]
	n.publishing = true
	w.publish(n, batch, true)
}

func (w *walSim) publish(n *walNode, batch []*walReq, serialized bool) {
	sizes := make([]int64, len(batch))
	for i, r := range batch {
		sizes[i] = int64(r.size)
	}
	w.rmw(n, 1, func() {
		w.ptrs = append(w.ptrs, sizes...)
		w.sample()
	}, func(ok bool) {
		if ok {
			w.batches++
			w.batchEntries += len(batch)
			for _, r := range batch {
				r.ack()
			}
			if g := w.p.GossipSendUs * float64(w.p.Replicas) / 1000; g > 0 {
				n.cpu.Submit(g, nil)
			}
			w.maybeCompact()
		} else {
			w.gaveUp += len(batch)
			// the clients see a failed push; free the closed loop slot
			for _, r := range batch {
				r.ack()
			}
		}
		if serialized {
			n.publishing = false
			w.kick(n)
		}
	})
}

func (w *walSim) sample() {
	if w.measuring || w.acks == 0 {
		w.ptrSum += float64(len(w.ptrs))
		w.ptrN++
	}
	if len(w.ptrs) > w.ptrMax {
		w.ptrMax = len(w.ptrs)
	}
}

// rmw performs the optimistic index read-modify-write: GET, local index CPU,
// conditional PUT evaluated at the server. mutate runs at the commit instant
// of a successful conditional PUT. kind 1 = push, 2 = compaction (conflict
// accounting). done reports success (false after MaxAttempts conflicts).
func (w *walSim) rmw(n *walNode, kind int, mutate func(), done func(ok bool)) {
	var attempt func(k int)
	attempt = func(k int) {
		if kind == 1 {
			w.attempts++
		}
		g := w.p.Store.Get.Sample(w.rG) + w.xfer(float64(len(w.ptrs))*150)
		w.eng.After(g*serverFrac, func() {
			seen := w.version
			npt := len(w.ptrs)
			w.eng.After(g*(1-serverFrac), func() {
				cpu := w.p.IndexBaseCPUMs + w.p.IndexPerEntryCPUUs*float64(npt)/1000
				commit := func() {
					pl := w.p.Store.PutIf.Sample(w.rP)
					w.eng.After(pl*serverFrac, func() {
						if w.version == seen {
							w.version++
							w.casOK++
							mutate()
							w.eng.After(pl*(1-serverFrac), func() { done(true) })
							return
						}
						if kind == 1 {
							w.conflicts++
						} else {
							w.cConf++
						}
						w.eng.After(pl*(1-serverFrac), func() {
							if k >= w.p.MaxAttempts {
								done(false)
								return
							}
							d := math.Min(w.p.BackoffBaseMs*math.Pow(2, float64(min(k-1, 10))), w.p.BackoffMaxMs)
							d = d/2 + w.rB.Float64()*d/2
							w.eng.After(d, func() { attempt(k + 1) })
						})
					})
				}
				if cpu > 0 {
					n.cpu.Submit(cpu, commit)
				} else {
					commit()
				}
			})
		})
	}
	attempt(1)
}

// maybeCompact starts a compaction job on the primary when the policy has a
// plan and none is running. The job downloads the constituent packs, spends
// CPU on the primary to merge them, uploads the merged pack and replaces the
// merged pointers with one through an index CAS (retried on conflict).
func (w *walSim) maybeCompact() {
	c := w.p.Compaction
	if !c.Enabled || w.compacting {
		return
	}
	i, j, ok := c.Policy.Plan(w.ptrs)
	if !ok {
		return
	}
	w.compacting = true
	var bytes int64
	for _, s := range w.ptrs[i:j] {
		bytes += s
	}
	b := float64(bytes)
	dl := 0.0
	for k := i; k < j; k++ { // parallel GETs: the slowest wins
		dl = math.Max(dl, w.p.Store.Get.Sample(w.rG))
	}
	dl += w.xfer(b)
	w.eng.After(dl, func() {
		cpu := c.MergeFixedMs + b/(c.MergeMBps*1e3)
		w.nodes[0].cpu.Submit(cpu, func() {
			w.cCPU += cpu
			up := w.p.Store.Put.Sample(w.rP) + w.xfer(b*c.Shrink)
			w.eng.After(up, func() {
				merged := int64(b * c.Shrink)
				w.rmw(w.nodes[0], 2, func() {
					// only compaction rewrites prefixes and pushes only append,
					// so [i, j) still holds exactly the planned pointers.
					w.ptrs = append(w.ptrs[:i], append([]int64{merged}, w.ptrs[j:]...)...)
					w.cMerges++
					w.cBytes += b
					w.sample()
				}, func(bool) {
					w.compacting = false
					w.maybeCompact()
				})
			})
		})
	})
}
