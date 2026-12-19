package workspace

import (
	"fmt"
	"path/filepath"
	"testing"

	"crease/internal/monitor"
)

func BenchmarkUpdateDiscovery(b *testing.B) {
	const cachedCount = 50_000
	basePaths := make([]string, cachedCount)
	for i := range cachedCount {
		basePaths[i] = fmt.Sprintf("dir%03d/sub%02d/file%05d.txt", i/500, (i/25)%20, i)
	}

	for _, batchSize := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("removed=%d", batchSize), func(b *testing.B) {
			w, err := Init(filepath.Join(b.TempDir(), "work"))
			if err != nil {
				b.Fatal(err)
			}
			defer w.Close()

			events := make([]monitor.Event, batchSize)
			stride := cachedCount / batchSize
			for i := range batchSize {
				events[i] = monitor.Event{Path: basePaths[i*stride]}
			}
			resp := monitor.Response{
				Epoch:  "bench-epoch",
				Seq:    2,
				Events: events,
			}

			scratch := make([]string, cachedCount)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				copy(scratch, basePaths)
				w.discovered = scratch[:cachedCount]
				w.discoveryReady = true
				w.monitorEpoch = "bench-epoch"
				w.monitorSeq = 1
				w.indexDirty = false
				b.StartTimer()

				if err := w.updateDiscovery(&resp); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if len(w.discovered) != cachedCount-batchSize {
				b.Fatalf("unexpected discovered count: got %d, want %d", len(w.discovered), cachedCount-batchSize)
			}
		})
	}
}
