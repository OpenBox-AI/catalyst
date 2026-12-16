package finops

import (
	"testing"
)

func TestOldAccountingProjectionRebuildsWithoutLedgerChange(t *testing.T) {
	s, st := enabledStore(t)
	if err := s.Record(observation(st.Epoch, "one")); err != nil {
		t.Fatal(err)
	}
	before := summary(t, s)
	db := openStoreDB(t, s)
	_, err := db.Exec("UPDATE finops_meta SET data=json_set(data,'$.accounting_version',0)")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("UPDATE finops_units SET total=999")
	if err != nil {
		t.Fatal(err)
	}
	after := summary(t, s)
	if after.Sequence != before.Sequence || after.Coding.Tokens.Total == nil || *after.Coding.Tokens.Total != 19 {
		t.Fatalf("stale projection retained: %+v", after)
	}
}
