package main

func (a *app) reportLMS() {
	statuses := a.providers(true)
	if len(statuses) == 0 {
		a.rowSeverity("info")
		a.row("inference providers", "none installed")
	}
	for _, p := range statuses {
		a.row("inference provider", "%s", describeProvider(p))
	}
}
func onOff(on bool) string {
	return map[bool]string{true: "on", false: "off"}[on]
}
