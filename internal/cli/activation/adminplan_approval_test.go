package activation

import (
	"strings"
	"testing"
)

// The approval key's and the engine's operations travel in the hooks plans:
// install kinds in an install plan, remove kinds in a remove plan. The pin and
// the service take no arguments: the elevated step makes the key, and the
// service runs the administrator-owned engine.
func TestHooksPlansCarryTheApprovalKeyOperations(t *testing.T) {
	pin := AdminOp{Kind: AdminOpWriteApprovalPin}
	service := AdminOp{Kind: AdminOpInstallApprovalService}
	engine := AdminOp{Kind: AdminOpInstallEngine, Args: map[string]string{"source": "/opt/x/openbox"}}
	for name, p := range map[string]AdminPlan{
		"pin alone":         {Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{pin}},
		"service alone":     {Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{service}},
		"engine and both":   {Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{engine, pin, service}},
		"remove all":        {Purpose: AdminPurposeRemoveHooks, Ops: []AdminOp{{Kind: AdminOpRemoveApprovalPin}, {Kind: AdminOpRemoveApprovalService}, {Kind: AdminOpRemoveEngine}}},
		"pin beside a hook": {Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{engine, {Kind: AdminOpWriteManagedCodex}, pin}},
	} {
		if err := p.validate(); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	for name, tc := range map[string]struct {
		plan AdminPlan
		want string
	}{
		"pin in a remove plan":    {AdminPlan{Purpose: AdminPurposeRemoveHooks, Ops: []AdminOp{pin}}, "cannot hold"},
		"removal in install plan": {AdminPlan{Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{{Kind: AdminOpRemoveApprovalPin}}}, "cannot hold"},
		"pin in a proxy plan":     {AdminPlan{Purpose: AdminPurposeActivate, Ops: []AdminOp{pin}}, "cannot hold"},
		"pin twice":               {AdminPlan{Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{pin, pin}}, "twice"},
		"pin with a key id":       {AdminPlan{Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{{Kind: AdminOpWriteApprovalPin, Args: map[string]string{"key_id": "ab"}}}}, "takes no argument"},
		"service with an engine":  {AdminPlan{Purpose: AdminPurposeInstallHooks, Ops: []AdminOp{{Kind: AdminOpInstallApprovalService, Args: map[string]string{"engine": `/opt/x/openbox.exe`}}}}, "takes no argument"},
	} {
		if err := tc.plan.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	for _, kind := range []string{AdminOpWriteApprovalPin, AdminOpInstallEngine, AdminOpRemoveEngine} {
		if !ApprovalOp(kind) {
			t.Errorf("ApprovalOp(%s) = false", kind)
		}
	}
	if ApprovalOp(AdminOpWriteManagedClaude) {
		t.Error("ApprovalOp misclassifies a managed-hooks kind")
	}
}
