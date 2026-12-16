//go:build windows

package laneservice

import (
	"strings"
	"testing"
)

func TestWindowsRegisteredTaskPermissions(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	plan := taskXML(home, label, state.Name, sid)
	grants := "(A;;FA;;;SY)(A;;FA;;;" + sid + ")(A;;FR;;;" + sid + ")"
	legacy := savedTaskXML(plan, "D:"+grants)
	protected := savedTaskXML(plan, "D:P"+grants)
	for _, saved := range []string{legacy, protected, savedTaskXML(plan, "D:(A;;GA;;;SY)(A;;GA;;;"+sid+")(A;;GR;;;"+sid+")")} {
		if err := compareTaskXML(saved, plan); err != nil {
			t.Fatal(err)
		}
	}
	if equivalentTaskXML(legacy, protected) {
		t.Fatal("change to recorded DACL inheritance protection was ignored")
	}
	for _, sd := range []string{"D:", "D:NO_ACCESS_CONTROL", "D:P(A;;GA;;;SY)", "D:P(A;;FR;;;" + sid + ")(A;;GA;;;SY)", "D:" + grants + "(A;;FR;;;BU)", "D:P(A;ID;FA;;;SY)(A;;GA;;;" + sid + ")", "O:BUD:" + grants, "D:" + grants + "S:(AU;SA;FR;;;WD)"} {
		bad := savedTaskXML(plan, sd)
		if validateTaskXML(bad, home, label, state.Name, sid) == nil || equivalentTaskXML(plan, bad) {
			t.Errorf("unsafe recorded descriptor accepted: %s", sd)
		}
	}
	prior := *state
	*state = WindowsTaskState{Name: prior.Name, Exists: true, XML: legacy, Enabled: true, Running: true}
	if err := WindowsStopTaskForRecovery(home, label, prior, []string{plan}); err != nil {
		t.Fatal(err)
	}
	if err := WindowsRestoreTask(home, label, prior, []string{plan}); err != nil || state.Exists {
		t.Fatalf("previously interrupted setup could not recover: %v", err)
	}
	if equivalentTaskXML(plan, strings.Replace(legacy, "<WakeToRun>false", "<WakeToRun>true", 1)) {
		t.Fatal("valid access rules hid an effective settings change")
	}
}
