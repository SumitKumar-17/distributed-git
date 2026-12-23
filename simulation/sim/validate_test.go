package sim

import (
	"math"
	"testing"
)

func fixtureCal() *Calibration {
	return &Calibration{
		Source: "synthetic-test-fixture", PushBaselineMs: 60, PushSyncReplicaMs: 66, PushSyncSimMs: 76, SyncSimOneWayMs: 5, SyncReplicaCount: 3,
		CloneBaselineMs: 50, Cores: 4,
		WALTotalMs: map[int]float64{4: 7}, WALTotalSimMs: map[int]float64{4: 27}, WALSimStoreMs: 5,
		LagGossipP50Ms: 8, LagAEP50Ms: 58, LagAEMaxMs: 104, LagAEIntervalMs: 100,
		Scaling: &CalScaling{PushClients: 4, ClonePerRep: 2, Series: []CalScaleSeries{
			{ID: "sync-replica", Kind: "sync-replica", Points: []CalScalePoint{{Replicas: 2, ClonesPerMin: 3000, PushesPerMin: 600}}},
			{ID: "halyard-sim-put5ms", Kind: "halyard", SimLatencyMs: 5, Points: []CalScalePoint{{Replicas: 2, ClonesPerMin: 3000, PushesPerMin: 600}}},
		}},
	}
}

func TestValidateOnFixture(t *testing.T) {
	rows := Validate(fixtureCal(), 1)
	if len(rows) < 8 {
		t.Fatalf("only %d rows", len(rows))
	}
	for _, r := range rows {
		if math.IsNaN(r.Predicted) || r.Predicted <= 0 {
			t.Errorf("bad prediction %+v", r)
		}
		if r.Group == "wal_persistence" && math.Abs(r.Predicted-27) > 1e-6 {
			t.Errorf("wal persistence predicted %v want 27 (7 local + 4 x 5)", r.Predicted)
		}
		if r.Kind == "calibration" && math.Abs(r.ErrPct) > 5 {
			t.Errorf("calibrated row off by %.1f%%: %+v", r.ErrPct, r)
		}
	}
}
