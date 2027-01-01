//go:build rune_desktop && !rune_official

package sysinfo

func init() {
	appMain = "/Contents/MacOS/catalyst-rune"
	installedApps = []string{"/Applications/Catalyst Rune Dev.app"}
}
