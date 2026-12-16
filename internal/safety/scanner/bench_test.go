package scanner

import (
	"context"
	"fmt"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

// BenchmarkScanToolResult scans one tool result with the full runtime corpus
// as the resident scanner does (four engine workers, the default regexp2
// budget). Run it under the scanner's GC settings and under Go's defaults to
// see what the memory settings cost:
//
//	GOGC=50 GOMEMLIMIT=256MiB go test ./internal/safety/scanner -run '^$' -bench ScanToolResult
//	GOGC=100 GOMEMLIMIT=512MiB go test ./internal/safety/scanner -run '^$' -bench ScanToolResult
func BenchmarkScanToolResult(b *testing.B) {
	atr.InitBacktracking()
	c, err := atr.LoadRuntime()
	if err != nil {
		b.Fatal(err)
	}
	eng := atr.New(c, atr.Options{Workers: 4})
	for _, size := range []int{2 << 10, 20 << 10, 200 << 10, 1 << 20} {
		text := filler(size, size)
		blocks := []atr.Block{{Field: "tool_response", Text: text}}
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			b.SetBytes(int64(size))
			for i := 0; i < b.N; i++ {
				budget := atr.NewBudget(DefaultRegexp2Budget)
				eng.ScanCheckpointWithCoverage(atr.WithBudget(context.Background(), budget), "tool_result", "Read", blocks, nil)
			}
		})
	}
}
