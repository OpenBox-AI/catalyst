package finops

import (
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func projectionRows(t *testing.T, db *sql.DB, query string) [][]any {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var result [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func assertProjectionMatchesRebuild(t *testing.T, s *Store) {
	t.Helper()
	snapshot := func() map[string]any {
		t.Helper()
		grouped, err := s.Summary(Query{GroupBy: "day"})
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := s.Receipt(Query{Offset: 1, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		items, err := s.Items(Query{})
		if err != nil {
			t.Fatal(err)
		}
		db := openStoreDB(t, s)
		defer db.Close()
		return map[string]any{
			"grouped summary":   grouped,
			"paginated receipt": receipt,
			"items":             items,
			"unit rows":         projectionRows(t, db, "SELECT * FROM finops_units ORDER BY id"),
			"metadata":          projectionRows(t, db, "SELECT data FROM finops_meta"),
			"kept labels":       projectionRows(t, db, "SELECT project,label FROM finops_project_labels ORDER BY project"),
		}
	}
	before := snapshot()
	if err := s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	for i, got := range snapshot() {
		if !reflect.DeepEqual(got, before[i]) {
			t.Fatalf("projection %s differs after full rebuild", i)
		}
	}
}

func TestProjectionReconciliationMatchesRebuild(t *testing.T) {
	s, status := enabledStore(t)
	one := observation(status.Epoch, "one")
	one.Checkout = "/fixture/project-name"
	late := observation(status.Epoch, "late")
	late.SourceTime = late.SourceTime.AddDate(0, 0, -1)
	late.Provider = "codex"
	late.Raw = Tokens{Output: Ptr(0)}
	revision := one
	revision.ID = "revised"
	revision.MeasurementRevision = 2
	revision.Raw = Tokens{Total: Ptr(0)}
	muse := observation(status.Epoch, "muse-call")
	muse.Provider = "muse"
	for _, event := range []Observation{one, one, late, muse, revision} {
		if err := s.Record(event); err != nil {
			t.Fatal(err)
		}
		assertProjectionMatchesRebuild(t, s)
	}
	zone := "America/Los_Angeles"
	cur, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Configure(SettingsRequest{OperationID: "zone", Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Timezone: &zone}); err != nil {
		t.Fatal(err)
	}
	assertProjectionMatchesRebuild(t, s)

}

func TestIndependentProjectionAppendKeepsUnrelatedRows(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "one")); err != nil {
		t.Fatal(err)
	}
	summary(t, s)
	db := openStoreDB(t, s)
	if _, err := db.Exec(`CREATE TABLE projection_mutations(kind TEXT);
CREATE TRIGGER count_projection_insert AFTER INSERT ON finops_units BEGIN INSERT INTO projection_mutations VALUES ('insert'); END;
CREATE TRIGGER count_projection_update AFTER UPDATE ON finops_units BEGIN INSERT INTO projection_mutations VALUES ('update'); END;
CREATE TRIGGER count_projection_delete AFTER DELETE ON finops_units BEGIN INSERT INTO projection_mutations VALUES ('delete'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(observation(status.Epoch, "two")); err != nil {
		t.Fatal(err)
	}
	if summary(t, s).Coding.Units != 2 {
		t.Fatal("missing independent unit")
	}
	if got := projectionRows(t, db, "SELECT kind FROM projection_mutations"); !reflect.DeepEqual(got, [][]any{{"insert"}}) {
		t.Fatalf("unit mutations = %v; want one insert and retained table triggers", got)
	}
}

func TestProjectionRollbackAndConcurrentRetry(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "first")); err != nil {
		t.Fatal(err)
	}
	summary(t, s)
	db := openStoreDB(t, s)
	rowsQuery := "SELECT * FROM finops_units ORDER BY id"
	metaQuery := "SELECT data FROM finops_meta"
	rows, meta := projectionRows(t, db, rowsQuery), projectionRows(t, db, metaQuery)
	if err := s.Record(observation(status.Epoch, "next")); err != nil {
		t.Fatal(err)
	}
	// Abort publication of the new head after the unit changes have executed.
	if _, err := db.Exec(`CREATE TRIGGER interrupt_projection BEFORE INSERT ON finops_meta BEGIN SELECT RAISE(ABORT,'interrupted projection'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Summary(Query{}); err == nil || !strings.Contains(err.Error(), "interrupted projection") {
		t.Fatalf("expected injected failure, got %v", err)
	}
	if !reflect.DeepEqual(projectionRows(t, db, rowsQuery), rows) || !reflect.DeepEqual(projectionRows(t, db, metaQuery), meta) {
		t.Fatal("failed refresh changed published units or head")
	}
	if _, err := db.Exec("DROP TRIGGER interrupt_projection"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type result struct {
		summary Summary
		err     error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() { <-start; got, err := s.Summary(Query{}); results <- result{got, err} }()
	}
	close(start)
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err != nil || r.summary.Coding.Units != 2 {
			t.Fatalf("concurrent retry returned %d units: %v", r.summary.Coding.Units, r.err)
		}
	}
	assertProjectionMatchesRebuild(t, s)
}

func TestProjectionRebuildRepairsDamagedDerivedSchema(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "original")); err != nil {
		t.Fatal(err)
	}
	before := summary(t, s)
	db := openStoreDB(t, s)
	for _, damage := range []string{"DROP TABLE finops_units", "DROP TABLE finops_units; CREATE TABLE finops_units(unrelated INTEGER)"} {
		if _, err := db.Exec(damage); err != nil {
			t.Fatal(err)
		}
		if err := s.Rebuild(); err != nil {
			t.Fatal(err)
		}
		if got := summary(t, s); !reflect.DeepEqual(got, before) {
			t.Fatal("rebuilding damaged tables changed accounting")
		}
		st, err := s.loadState(0)
		if err != nil || len(st.Observations) != 1 || st.Observations["original"].CanonicalID != "original" {
			t.Fatalf("authoritative observation after recovery: %v", err)
		}
	}
}

// An in-place correction can preserve the primary key while crossing SQL NULL.
// Exercise both directions against the writer without changing any other field.
func TestProjectionSameKeyNullableValue(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "same")); err != nil {
		t.Fatal(err)
	}
	summary(t, s)
	db := openStoreDB(t, s)
	stmt, err := db.Prepare(projectionInsert(false))
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	rows := projectionRows(t, db, "SELECT * FROM finops_units WHERE id='same'")
	if len(rows) != 1 {
		t.Fatal("missing fixture unit")
	}
	row := rows[0]
	col := slices.Index(projectionColumns, "reported")
	for _, v := range []any{int64(0), nil} {
		row[col] = v
		result, err := stmt.Exec(row...)
		if err != nil {
			t.Fatal(err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			t.Fatalf("reported=%v updated %d rows: %v", v, n, err)
		}
		if got := projectionRows(t, db, "SELECT reported FROM finops_units WHERE id='same'"); !reflect.DeepEqual(got, [][]any{{v}}) {
			t.Fatalf("got %v want reported=%v", got, v)
		}
	}
}
