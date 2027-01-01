package main

import (
	"context"
	"io"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
)

// runSearch answers one history-query.v1 document (api/history-query.v1.schema.json)
// read from stdin, across every session in the store:
//
//	openbox search --json --query-stdin [--no-ingest]
//
// The document comes on stdin because its text may be anything the developer
// typed. `timeline --session-ref S --query-stdin` answers the same document
// for one session with the same output.
func (a *app) runSearch(args []string) int {
	seen := map[string]bool{}
	for _, arg := range args {
		switch arg {
		case "--json", "--query-stdin", "--no-ingest":
			if seen[arg] {
				return a.searchFailure(&timeline.Error{Code: "invalid_query"})
			}
			seen[arg] = true
		default:
			return a.searchFailure(&timeline.Error{Code: "invalid_query"})
		}
	}
	if !seen["--json"] || !seen["--query-stdin"] {
		return a.searchFailure(&timeline.Error{Code: "invalid_query"})
	}
	raw, err := readHistoryQueryInput(a.stdin)
	if err != nil {
		return a.searchFailure(err)
	}
	q, err := readindex.DecodeHistoryQuery(raw)
	if err != nil {
		return a.searchFailure(err)
	}
	return a.answerHistoryQuery(q, seen["--no-ingest"], a.searchFailure)
}

func (a *app) searchFailure(err error) int {
	return a.readFailure(err, "Search request could not be completed.")
}

// readHistoryQueryInput reads one document's bytes from stdin, refusing more
// than a document may hold.
func readHistoryQueryInput(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, &timeline.Error{Code: "invalid_query"}
	}
	raw, err := io.ReadAll(io.LimitReader(r, readindex.MaxHistoryQueryBytes+1))
	if err != nil || len(raw) > readindex.MaxHistoryQueryBytes {
		return nil, &timeline.Error{Code: "invalid_query"}
	}
	return raw, nil
}

// answerHistoryQuery writes the search document for q:
//
//	{"schema_version":N,"mode":"search","hits":[...],"page":{"limit":L,"next_cursor":"..."}}
//
// with "index":{"stale":true,...} when the store was read without the
// ingest a stale heartbeat calls for (--no-ingest).
func (a *app) answerHistoryQuery(q readindex.HistoryQuery, noIngest bool, fail func(error) int) int {
	home, err := devconfig.Home()
	if err != nil {
		return fail(&timeline.Error{Code: "index_unavailable"})
	}
	mode := readindex.IngestIfStale
	if noIngest {
		mode = readindex.NoIngest
	}
	db, ready, st, err := readindex.OpenForWholeRead(home, indexSources(home), time.Now(), mode)
	if err != nil || !ready {
		db.Close()
		return fail(&timeline.Error{Code: "index_unavailable"})
	}
	defer db.Close()
	// The budget covers the query, never the ingest before it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := db.Search(ctx, q)
	if err != nil {
		return fail(err)
	}
	provenance := make(map[string]string)
	for i := range res.Hits {
		hit := &res.Hits[i]
		id, ok := provenance[hit.SessionRef]
		if !ok {
			id, err = archivedSessionProvenance(ctx, db, hit.SessionRef)
			if err != nil {
				return fail(err)
			}
			provenance[hit.SessionRef] = id
		}
		hit.Archived, hit.BackupID = id != "", id
	}
	doc := map[string]any{"mode": "search", "hits": res.Hits, "page": res.Page}
	if st.Stale {
		doc["index"] = staleIndexReport(st)
	}
	line, err := machine.DocumentLine(doc)
	if err != nil {
		return fail(&timeline.Error{Code: "query_budget_exceeded"})
	}
	if _, err := a.stdout.Write(line); err != nil {
		return exitError
	}
	return exitOK
}
