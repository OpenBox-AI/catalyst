package main

// The check update service exists only on macOS. Windows asks for
// administrator approval on each update.
const (
	checkServiceCommand      = "check-update-service"
	checkServiceApplyCommand = "check-update-apply"
)

func checkServiceAvailable() bool     { return false }
func checkServiceInstalled() bool     { return false }
func installCheckService() error      { return nil }
func removeCheckService() error       { return nil }
func runCheckService() int            { return exitError }
func runCheckServiceApply(string) int { return exitError }

func (a *app) autoUpdateManagedEngine() int {
	return a.desktopManagedEngineAction(false, false)
}
