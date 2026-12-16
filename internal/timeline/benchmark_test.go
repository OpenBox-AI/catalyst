package timeline

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineBoundedPreviewPreservesSearchAndSourceFlags(t *testing.T) {
	for _, limit := range []int{512, 8192} {
		r := toolRecord("codex", "call", "invocation", "result_received")
		value := strings.Repeat("界", 4096) + "needle-after-preview"
		f := trace.CaptureField(value, true, true)
		sourceTruncated := true
		f.Truncated = &sourceTruncated
		r.Activity.Content = map[string]trace.ContentAvailability{"input": f.Availability()}
		r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": f}}
		b, e := NewBuilder(testScope, Options{BodyLimit: limit, Query: "needle-after-preview"})
		if e != nil {
			t.Fatal(e)
		}
		if e = b.Add("evidence", r); e != nil {
			t.Fatal(e)
		}
		acts, e := b.Build(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		if len(acts) != 1 {
			t.Fatalf("activities = %d", len(acts))
		}
		got := acts[0]
		field, ok := got.Content["input"]
		if !ok || field.Value == nil || field.Truncated == nil {
			t.Fatal("missing captured input or source flag")
		}
		if !got.Matches || !utf8.ValidString(*got.Content["input"].Value) || len(*got.Content["input"].Value) > limit || !*field.Truncated || !got.RepresentationTruncated["input"] {
			t.Fatalf("bounded preview lost search, UTF-8 or source/representation flags at limit %d", limit)
		}
	}
}

// End-user latency/RSS is measured separately with the actual CLI. This benchmark
// isolates projection allocations while preserving complete evidence membership.
func BenchmarkTimelineProjection(b *testing.B) {
	for _, count := range []int{3000, 30000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			records := make([]trace.Record, count)
			for i := range records {
				r := toolRecord("codex", fmt.Sprint(i/2), fmt.Sprint(i/2), "result_received")
				value := "small fixture"
				if (i/2)%10 == 0 {
					value = strings.Repeat("x", 16384)
				}
				field := trace.CaptureField(value, true, true)
				r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
				r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
				records[i] = r
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				builder, e := NewBuilder(testScope, Options{BodyLimit: 512})
				if e != nil {
					b.Fatal(e)
				}
				for i, r := range records {
					if e = builder.Add(fmt.Sprint(i), r); e != nil {
						b.Fatal(e)
					}
				}
				acts, e := builder.Build(context.Background())
				if e != nil {
					b.Fatal(e)
				}
				if len(acts) != count/2 {
					b.Fatalf("lost evidence groups: %d", len(acts))
				}
			}
		})
	}
}

func TestTimelineListProjectionPreservesFullQuerySemantics(t *testing.T) {
	for _, query := range []string{"", "after-preview"} {
		full, _ := NewBuilder(testScope, Options{Query: query, BodyLimit: 512})
		list, _ := NewBuilder(testScope, Options{Query: query, BodyLimit: 512, ListOnly: true})
		for i := range 80 {
			r := toolRecord("codex", fmt.Sprint(i/2), fmt.Sprint(i/2), "result_received")
			r.Correlation.TurnID = fmt.Sprint(i / 10)
			value := strings.Repeat("x", 1024) + fmt.Sprint(i) + "after-preview"
			f := trace.CaptureField(value, true, true)
			r.Activity.Content = map[string]trace.ContentAvailability{"input": f.Availability()}
			r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": f}}
			for _, b := range []*Builder{full, list} {
				if err := b.Add(fmt.Sprint(i), r); err != nil {
					t.Fatal(err)
				}
			}
		}
		a, err := full.Build(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		b, err := list.Build(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(a) != len(b) {
			t.Fatal("list lost activities")
		}
		for i := range a {
			if !reflect.DeepEqual(a[i].Item, b[i].Item) || !reflect.DeepEqual(a[i].Usage, b[i].Usage) || a[i].Completeness != b[i].Completeness || a[i].Matches != b[i].Matches {
				t.Fatal("list projection changed observable facts")
			}
			if len(b[i].Facts)+len(b[i].Evidence)+len(b[i].Content)+len(b[i].RepresentationTruncated) != 0 {
				t.Fatal("list retained detail-only data")
			}
		}
		cursor := ""
		for {
			first, err := Query(context.Background(), testScope, "boundary", a, Filters{Query: query}, cursor, false)
			if err != nil {
				t.Fatal(err)
			}
			second, err := Query(context.Background(), testScope, "boundary", b, Filters{Query: query}, cursor, false)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(first, second) {
				t.Fatal("list changed filtering, paging, groups, usage or coverage")
			}
			cursor = first.Page.NextCursor
			if cursor == "" {
				break
			}
		}
	}
}
