package sysinfo

import "testing"

// Without the undocumented call, the table still names processes and their live parents.
func TestKernelTableWithoutUniqueIDs(t *testing.T) {
	old := hasUniqueIDs
	hasUniqueIDs = func() bool { return false }
	defer func() { hasUniqueIDs = old }()
	TestKernelTableKeepsTheParent(t)
}
