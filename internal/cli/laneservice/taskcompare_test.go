package laneservice

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func savedTaskXML(plan, descriptor string) string {
	// These are the differences reported by the Windows installer. A real
	// registration is also exercised in the Windows CI job.
	orderA := "<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>"
	orderB := "<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>"
	xml := strings.NewReplacer(
		orderA+orderB, orderB+orderA,
		"<Interval>PT1M</Interval><Count>999</Count>", "<Count>999</Count><Interval>PT1M</Interval>",
		"<LogonTrigger><Enabled>true</Enabled>", "<LogonTrigger>",
		"<Priority>7</Priority>", "",
		"<Hidden>false</Hidden>", "<WakeToRun>false</WakeToRun>",
		"<AllowStartOnDemand>true</AllowStartOnDemand>", "",
		"<AllowHardTerminate>true</AllowHardTerminate>", "",
		"<RunOnlyIfIdle>false</RunOnlyIfIdle>", "",
		"<RunLevel>LeastPrivilege</RunLevel>", "",
		"<RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>", "",
	).Replace(plan)
	// Task and Settings are xs:all groups. The Scheduler can export them in
	// a different order than ITaskDefinition.XmlText used for the journal.
	principals := strings.Index(xml, "<Principals>")
	settings := strings.Index(xml, "<Settings>")
	actions := strings.Index(xml, "<Actions ")
	xml = xml[:principals] + xml[settings:actions] + xml[principals:settings] + xml[actions:]
	if descriptor != "" {
		xml = strings.Replace(xml, "</RegistrationInfo>", "<SecurityDescriptor>"+descriptor+"</SecurityDescriptor></RegistrationInfo>", 1)
	}
	return xml
}

func TestWindowsRegisteredTaskComparison(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	plan := taskXML(home, label, state.Name, sid)
	saved := savedTaskXML(plan, "")
	if err := compareTaskXML(plan, saved); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []struct{ before, after string }{
		{"<WakeToRun>false", "<WakeToRun>true"},
		{"<Count>999", "<Count>1"},
		{"<LogonTrigger>", "<LogonTrigger><Enabled>false</Enabled>"},
		{"<Actions", "<Data>unrecorded</Data><Actions"},
		{"<Settings>", "<Settings><Priority>6</Priority>"},
		{"<Settings>", "<Settings><Hidden>true</Hidden>"},
		{"<WakeToRun>false", "<Hidden>false</Hidden><Hidden>false</Hidden><WakeToRun>false"},
		{"lane-run --config", "different --config"},
		{sid, "S-1-5-18"},
	} {
		changed := strings.Replace(saved, edit.before, edit.after, 1)
		if changed == saved || equivalentTaskXML(plan, changed) {
			t.Errorf("unverified change to %s", edit.before)
		}
	}
}

func TestWindowsStartVerifiesRegistrationBeforeRunning(t *testing.T) {
	for _, edit := range []string{"none", "after register", "before resume", "permissions before resume"} {
		t.Run(edit, func(t *testing.T) {
			home, label, sid, state, calls := taskHarness(t)
			prior := *state
			plan := taskXML(home, label, state.Name, sid)
			saved := savedTaskXML(plan, "")
			base := runTaskRequest
			runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
				if r.Op == "resume" {
					if r.ExpectedXML != saved || r.XML != saved || r.ExpectedDACL != "registered ACL" {
						t.Fatal("start did not use the raw registered revision")
					}
					if edit == "permissions before resume" {
						return taskResponse{}, errors.New("registered ACL changed before resume")
					}
					if edit == "before resume" {
						state.XML = strings.Replace(saved, "<Count>999", "<Count>7", 1)
					}
				}
				out, err := base(ctx, r)
				if r.Op == "register" && err == nil {
					if r.Enabled || r.Running {
						t.Fatal("registration enabled the task before verification")
					}
					state.XML = saved
					if edit == "after register" {
						state.XML = strings.Replace(saved, "<Count>999", "<Count>7", 1)
					}
					out.WindowsTaskState = *state
					out.DACL = "registered ACL"
				}
				return out, err
			}
			err := WindowsStartTaskForSetup(home, label, prior, []string{plan}, plan)
			if edit == "none" {
				if err != nil || !state.Running {
					t.Fatalf("registered task did not start: %v", err)
				}
				if err := WindowsStopTaskForRecovery(home, label, prior, []string{plan}); err != nil {
					t.Fatal(err)
				}
				if err := WindowsRestoreTask(home, label, prior, []string{plan}); err != nil || state.Exists {
					t.Fatalf("setup recovery: %v", err)
				}
				return
			}
			if err == nil || state.Running {
				t.Fatal("changed task started")
			}
			if edit == "after register" && (*calls)[len(*calls)-1].Op != "register" {
				t.Fatal("unverified registration was resumed")
			}
		})
	}
}
