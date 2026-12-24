package compaction

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/SumitKumar-17/distributed-git/internal/index"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// Runs the real compactor (real git packs, real merges, rebuild at the end)
// over pushes of lognormally distributed size, compacting after every push,
// and tracks the pointer count.
func TestRealCompactorPointerCountWithVariedPackSizes(t *testing.T) {
	if testing.Short() {
		t.Skip("pushes 80 real commits per case")
	}
	ctx := context.Background()
	for _, sigma := range []float64{0.3, 1.0} {
		st := storage.NewMemory()
		e := newEnv(t, st)
		c := e.compactor(t, st)
		r := rand.New(rand.NewSource(7))
		maxPtr := 0
		for i := 0; i < 80; i++ {
			size := int(math.Max(100, 6000*math.Exp(sigma*r.NormFloat64())))
			buf := make([]byte, size/2)
			r.Read(buf) // incompressible, so pack size tracks content size
			if err := e.push(fmt.Sprintf("s%d-%d-%s", i, size, hex.EncodeToString(buf))); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Compact(ctx, "o/r"); err != nil {
				t.Fatal(err)
			}
			idx, _, _ := index.Load(ctx, st, "o/r")
			maxPtr = max(maxPtr, len(idx.Entries))
		}
		idx, _, _ := index.Load(ctx, st, "o/r")
		t.Logf("sigma=%.1f 80 pushes: max pointers %d, final %d", sigma, maxPtr, len(idx.Entries))
		if maxPtr > 25 {
			t.Errorf("sigma=%.1f: %d pointers after 80 pushes", sigma, maxPtr)
		}
		assertRebuilds(t, st, e.head)
	}
}
