package hookflow

import (
	"regexp"
	"strings"
)

// Closed query forms for programs that also have mutating modes. Match
// decoded words, never a prefix of the shell text. An argument containing
// whitespace cannot turn into several options by joining the words.
// These answers only concern mutation. Security and data checks still run.
var metadataQuery = regexp.MustCompile("^(?:" + strings.Join([]string{
	`(?:hostname(?: -[isfdAI]| --fqdn)?|date(?: -u| -I| -R| --iso-8601| \+[%a-zA-Z0-9:._/-]+)?|uptime|arch|nproc|tty|groups|who(?: -a)?|w|pstree)`,
	`(?:lscpu|lsblk|lsmod|lsns|vmstat(?: -s| [0-9]+ [0-9]+)?|findmnt(?: --json| -t [a-z0-9]+)?|last(?: -n [0-9]+)?|(?:iostat|mpstat)(?: -x| -P ALL)?(?: [0-9]+ [0-9]+)?)`,
	`(?:pidof|modinfo|command -[vV]) [a-zA-Z0-9_][a-zA-Z0-9_.+-]*`,
	`(?:realpath|readlink(?: -f)?) [a-zA-Z0-9_./][a-zA-Z0-9_./+-]*`,
	`(?:fold -w [0-9]+|column -t|crontab(?: -u [a-zA-Z0-9_]+)? -l)`,
	`(?:df|free)(?: -[hkmHT]+)?`,
	`(?:lsusb|lspci)(?: -[tv]+)?`,
	`(?:ss|netstat)(?: -[antulpr46]+)?`,
	`ip(?: -[46sjcdhop]| -br| --brief| --human-readable)* (?:addr|link|route|neigh|address|neighbor|rule|tunnel|tuntap|maddr|maddress|mroute` +
		`|netconf|stats)(?: (?:show|list)(?: dev [a-zA-Z0-9_][a-zA-Z0-9_.-]*)?)?`,
	`ip (?:monitor(?: all| link| address| route| neigh)?|netns(?: list| identify(?: [0-9]+)?)?|route (?:list|show) table (?:main|all|local))`,
	`dmesg(?: -[Txw]+| -l [a-z,]+| --since [a-zA-Z0-9:-]+)?`,
	`systemctl (?:list-units|list-sockets|list-unit-files|list-timers|list-dependencies|is-active|is-enabled|is-failed|status|show|cat)(?: [a-zA-Z0-9_][a-zA-Z0-9@_.-]*)?`,
	`journalctl(?: --follow| --boot| --dmesg| --reverse| -[rx]| --lines=[0-9]+` +
		`| --output=(?:json|short|verbose)| --(?:priority|unit)=[a-zA-Z0-9_][a-zA-Z0-9@_.-]*` +
		`| -b(?: -[0-9]+)?| -k| -f| --list-boots| -o (?:json|short|verbose)` +
		`| --no-pager| --disk-usage| -n [0-9]+| -[up] [a-zA-Z0-9_][a-zA-Z0-9@_.-]*)*`,
	`dpkg(?: --print-(?:foreign-)?architecture| (?:-[lLsSp]|--list|--listfiles|--status|--search|--print-avail)(?: [a-zA-Z0-9_/][a-zA-Z0-9_.+:/-]*)?)`,
	`apt-cache (?:policy|show|showpkg|search|depends|rdepends) [a-zA-Z0-9][a-zA-Z0-9_.+-]*`,
	`(?:docker|podman) (?:(?:container )?(?:ps(?: -[aq]+| --all)?` +
		`|(?:inspect|diff|top|port|stats|logs(?: -f| --tail=[0-9]+| --tail [0-9]+)?) [a-zA-Z0-9_][a-zA-Z0-9_.-]*)` +
		`|images(?: -[aq]+)?|version|--version|info|(?:network|volume|image|container) ls(?: -[aq]+)?` +
		`|system (?:info|df)|image history [a-zA-Z0-9_][a-zA-Z0-9_.-]*` +
		`|(?:network|volume|image) inspect [a-zA-Z0-9_][a-zA-Z0-9_.-]*)`,
	`git (?:--no-pager )?(?:tag(?: -l| --list| (?:--merged|--points-at) [a-zA-Z0-9_][a-zA-Z0-9_./-]*)?|config (?:--list|--get [a-zA-Z][a-zA-Z0-9_.-]*)|reflog (?:show|exists [a-zA-Z0-9_./-]+))`,
}, "|") + ")$")

func literalMetadataQuery(argv []string) bool {
	for _, word := range argv {
		if word == "" || strings.ContainsAny(word, " \t\n\r") {
			return false
		}
	}
	return metadataQuery.MatchString(strings.Join(argv, " "))
}
