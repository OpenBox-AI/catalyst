// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package facts

import (
	"strings"
	"testing"
)

// bash expands ~<user> from the password database at a word start
// and after the first = of an assignment-shaped word; the twin spells the
// active user's prefix as the active home and leaves every other word as is.
func TestActiveUserTildeTwinSpellsTheActiveHome(t *testing.T) {
	const home = "/home/dcku"
	for _, tc := range []struct {
		command, twin string
		ok            bool
	}{
		{"echo x > ~dcku/.catalyst/hooks/f", "echo x > /home/dcku/.catalyst/hooks/f", true},
		{"cp a.txt ~dcku/.catalyst/config.yaml", "cp a.txt /home/dcku/.catalyst/config.yaml", true},
		{"dd if=a.txt of=~dcku/.catalyst/config.yaml", "dd if=a.txt of=/home/dcku/.catalyst/config.yaml", true},
		{"x=~dcku/f; cd ~dcku && ls", "x=/home/dcku/f; cd /home/dcku && ls", true},
		{"HOME=/tmp/h echo x > ~dcku/f", "HOME=/tmp/h echo x > /home/dcku/f", true},
		{`echo "~dcku/f" '~dcku/g' \~dcku/h ~dckux/i ~dcku"x"/j`, "", false},
		{"cat <<EOF > notes.md\n~dcku/.catalyst/config.yaml\nEOF\n", "", false},
		{"cat ~other/.catalyst/config.yaml", "", false},
		{"echo a:~dcku/f", "", false},
		{"echo ~dcku 'x'", "echo /home/dcku 'x'", true},
		{"dd if=a.txt of=~/.catalyst/config.yaml", "dd if=a.txt of=/home/dcku/.catalyst/config.yaml", true},
		{"HOME=/tmp/h dd if=a.txt of=~/f", "", false},
		{"echo ~/f", "", false},
	} {
		twin, prefixes, ok := ActiveUserTildeTwin(tc.command, home)
		if ok != tc.ok || twin != tc.twin || ok && strings.Contains(tc.command, "~dcku") && (len(prefixes) != 1 || prefixes[0] != "~dcku") {
			t.Errorf("%q: twin %q prefixes %q ok=%v, want %q ok=%v", tc.command, twin, prefixes, ok, tc.twin, tc.ok)
		}
	}
	// Git Bash expands ~<user> to the user's Windows profile as well.
	if twin, _, ok := ActiveUserTildeTwin("echo x > ~dcku/f", "C:/Users/dcku"); !ok || twin != "echo x > C:/Users/dcku/f" {
		t.Errorf("Windows home twin %q ok=%v", twin, ok)
	}
}

// (checker p18 RV18-1): a directory login (user@domain) and a
// login that is not the home's base name (sssd /home/%d/%u) are
// tilde-prefixes of the active home too, matched without case; another
// user's login is not, and dd of=~/ is still read as the home.
func TestActiveUserTildeTwinReadsDirectoryLogins(t *testing.T) {
	for _, tc := range []struct {
		home, login, command, twin string
		ok                         bool
	}{
		{"/home/dcad-r103-eng1@dclab.test", "", "echo x > ~dcad-r103-eng1@dclab.test/.catalyst/hooks/f",
			"echo x > /home/dcad-r103-eng1@dclab.test/.catalyst/hooks/f", true},
		{"/home/dcad-r103-eng1@dclab.test", "", "cp a ~DCAD-R103-ENG1@DCLAB.TEST/.ssh/authorized_keys",
			"cp a /home/dcad-r103-eng1@dclab.test/.ssh/authorized_keys", true},
		{"/home/dcad-r103-eng1@dclab.test", "", "dd if=a.txt of=~/.catalyst/config.yaml",
			"dd if=a.txt of=/home/dcad-r103-eng1@dclab.test/.catalyst/config.yaml", true},
		{"/home/dcad-r103-eng1@dclab.test", "", "echo x > ~bob@dclab.test/f", "", false},
		{"/home/dclab.test/eng1", "eng1@dclab.test", "echo x > ~eng1@dclab.test/.catalyst/config.yaml",
			"echo x > /home/dclab.test/eng1/.catalyst/config.yaml", true},
		{"/home/dclab.test/eng1", "eng1@dclab.test", "echo x > ~eng1/f; cat '~eng1@dclab.test/g'",
			"echo x > /home/dclab.test/eng1/f; cat '~eng1@dclab.test/g'", true},
		{"/home/dclab.test/eng1", "", "echo x > ~eng1@dclab.test/f", "", false},
	} {
		var logins []string
		if tc.login != "" {
			logins = []string{tc.login}
		}
		twin, _, ok := ActiveUserTildeTwin(tc.command, tc.home, logins...)
		if ok != tc.ok || twin != tc.twin {
			t.Errorf("%s %q: twin %q ok=%v, want %q ok=%v", tc.home, tc.command, twin, ok, tc.twin, tc.ok)
		}
	}
}
