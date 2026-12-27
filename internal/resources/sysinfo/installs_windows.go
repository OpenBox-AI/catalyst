package sysinfo

import "golang.org/x/sys/windows/registry"

func init() { winInstalls = readInstalls }

// readInstalls reads the uninstall entries of this user and of the computer. What cannot be read
// is left out.
func readInstalls() []winInstall {
	const list = `Software\Microsoft\Windows\CurrentVersion\Uninstall`
	var out []winInstall
	for _, at := range []struct {
		root registry.Key
		view uint32
	}{{registry.CURRENT_USER, 0}, {registry.LOCAL_MACHINE, registry.WOW64_64KEY}, {registry.LOCAL_MACHINE, registry.WOW64_32KEY}} {
		all, err := registry.OpenKey(at.root, list, registry.ENUMERATE_SUB_KEYS|at.view)
		if err != nil {
			continue
		}
		names, _ := all.ReadSubKeyNames(-1)
		for _, name := range names {
			k, err := registry.OpenKey(all, name, registry.QUERY_VALUE|at.view)
			if err != nil {
				continue
			}
			text := func(value string) string {
				s, kind, err := k.GetStringValue(value)
				if err == nil && kind == registry.EXPAND_SZ {
					s, err = registry.ExpandString(s)
				}
				if err != nil {
					return ""
				}
				return s
			}
			out = append(out, winInstall{location: text("InstallLocation"), icon: text("DisplayIcon")})
			k.Close()
		}
		all.Close()
	}
	return out
}
