//go:build windows

package main

import winreg "golang.org/x/sys/windows/registry"

// uacLetsProgramsRaiseThemselves reports an administrator account whose UAC
// setting lets a program raise itself without a prompt on the secure desktop:
// UAC off (EnableLUA 0), or an administrator consent behaviour other than
// "Always notify" (ConsentPromptBehaviorAdmin 2). A standard account always
// has to type an administrator's password, so it is never weak here.
func uacLetsProgramsRaiseThemselves() bool {
	if !tokenIsAdmin() {
		return false
	}
	k, err := winreg.OpenKey(winreg.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, winreg.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer k.Close()
	if lua, _, err := k.GetIntegerValue("EnableLUA"); err == nil && lua == 0 {
		return true
	}
	behaviour, _, err := k.GetIntegerValue("ConsentPromptBehaviorAdmin")
	return err != nil || behaviour != 2
}
