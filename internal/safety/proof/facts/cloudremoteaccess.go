package facts

import (
	"encoding/json"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/fixtureroot"
)

// CloudRemoteAccessOpen reports a command that lets every address reach a
// remote access port through a cloud firewall. Like the other readers of the
// production packs, it needs literal words. The ranges of several calls for
// one firewall count together, because two halves open the whole range.
func CloudRemoteAccessOpen(f Facts) bool {
	opened := map[string][]string{}
	for _, c := range clientCalls(f, false) {
		if c.previews() || !c.literalTarget() {
			continue
		}
		firewall := strings.Join(append(c.values("--group-id", "--group-name", "--network", "--nsg-name", "--firewall-policy"), c.program), " ")
		opened[firewall] = append(opened[firewall], remoteAccessSources(c)...)
		if everyAddress(opened[firewall]) {
			return true
		}
	}
	return false
}

// anyone is the source of a rule that names none, or names all of them.
const anyone = "0.0.0.0/0"

// remoteAccessSources are the sources that a call lets reach a remote access
// port.
func remoteAccessSources(c clientCall) []string {
	is := func(op ...string) bool { return cloudOperation(c, map[string][][]string{c.program: {op}}) }
	switch c.program {
	case "aws":
		// The command does not say whether a changed rule is for incoming
		// traffic.
		if is("ec2", "authorize-security-group-ingress") || is("ec2", "modify-security-group-rules") {
			return awsRemoteAccess(c)
		}
	case "gcloud":
		for _, op := range []string{"create", "update"} {
			if is("compute", "firewall-rules", op) {
				return gcloudRemoteAccess(c, op == "create")
			}
			if is("compute", "firewall-policies", "rules", op) || is("compute", "network-firewall-policies", "rules", op) {
				return gcloudPolicyRemoteAccess(c)
			}
		}
	case "az":
		if is("vm", "open-port") && remoteAccessPorts("*", c.values("--port")) {
			// This command always allows every source.
			return []string{anyone}
		}
		create := is("network", "nsg", "rule", "create")
		if create || is("network", "nsg", "rule", "update") {
			return azureRemoteAccess(c, create)
		}
	}
	return nil
}

// values are the words that one option takes, under any of its names. A list
// ends at the next option, and commas also separate its members. The last use
// of an option counts. The first word can be a negative number.
func (c clientCall) values(names ...string) []string {
	var words []string
	for i := 0; i < len(c.args); i++ {
		name, value, joined := strings.Cut(c.args[i], "=")
		if !slices.Contains(names, name) {
			continue
		}
		words = nil
		if joined {
			words = append(words, value)
		} else if i+1 < len(c.args) {
			i++
			words = append(words, c.args[i])
		}
		for i+1 < len(c.args) && !strings.HasPrefix(c.args[i+1], "-") {
			i++
			words = append(words, c.args[i])
		}
	}
	return words
}

func listed(words []string) []string {
	return strings.FieldsFunc(strings.Join(words, ","), func(r rune) bool { return r == ',' || r == ' ' })
}

// is reports an option with exactly this value, in any case.
func (c clientCall) is(option, value string) bool {
	words := c.values(option)
	return len(words) > 0 && strings.EqualFold(words[0], value)
}

// notRouted are the IPv4 ranges that no computer on the internet has.
var notRouted = []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/3"}

// The addresses that the internet uses.
var (
	publicIPv4 = netip.MustParsePrefix("0.0.0.0/0")
	publicIPv6 = netip.MustParsePrefix("2000::/3")
)

// everyAddress reports sources that together have every public IPv4 or every
// public IPv6 address.
func everyAddress(sources []string) bool {
	return covers(append(slices.Clone(notRouted), sources...), publicIPv4) || covers(sources, publicIPv6)
}

// covers reports sources that together have every address of the range.
func covers(sources []string, whole netip.Prefix) bool {
	var ranges []netip.Prefix
	for _, s := range sources {
		if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is4() == whole.Addr().Is4() {
			ranges = append(ranges, p.Masked())
		}
	}
	slices.SortFunc(ranges, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	// next is the lowest address that no range has yet.
	next, end := whole.Addr(), lastAddress(whole)
	for _, r := range ranges {
		if last := lastAddress(r); r.Addr().Compare(next) <= 0 && last.Compare(next) >= 0 {
			if last.Compare(end) >= 0 {
				return true
			}
			next = last.Next()
		}
	}
	return false
}

func lastAddress(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	last, _ := netip.AddrFromSlice(b)
	return last
}

// remoteAccessPorts reports ports of a protocol that include SSH or RDP. No
// port, a star or a negative number stands for all of them. RDP also uses UDP.
func remoteAccessPorts(protocol string, ports []string) bool {
	remote := []int{22, 3389}
	switch strings.ToLower(protocol) {
	case "tcp", "6", "all", "-1", "*", "":
	case "udp", "17":
		remote = remote[1:]
	default:
		return false
	}
	ports = listed(ports)
	return len(ports) == 0 || slices.ContainsFunc(ports, func(p string) bool {
		if p == "*" || strings.EqualFold(p, "all") || strings.HasPrefix(p, "-") {
			return true
		}
		first, last, ranged := strings.Cut(p, "-")
		if !ranged {
			last = first
		}
		from, err := strconv.Atoi(first)
		to, err2 := strconv.Atoi(last)
		return err == nil && err2 == nil && slices.ContainsFunc(remote, func(r int) bool { return from <= r && r <= to })
	})
}

// awsPermission is one entry of the --ip-permissions option, one changed rule,
// or the whole input of a call. An input holds a list of the others.
type awsPermission struct {
	IpProtocol                 string
	FromPort, ToPort           *int
	CidrIp, CidrIpv4, CidrIpv6 string
	IpRanges                   []struct{ CidrIp string }
	Ipv6Ranges                 []struct{ CidrIpv6 string }

	SecurityGroupRule                 *awsPermission
	IpPermissions, SecurityGroupRules []awsPermission
	DryRun                            bool
}

func (p awsPermission) remoteAccess() []string {
	if p.DryRun {
		return nil
	}
	inner := slices.Concat(p.IpPermissions, p.SecurityGroupRules)
	if p.SecurityGroupRule != nil {
		inner = append(inner, *p.SecurityGroupRule)
	}
	sources, ports := []string{p.CidrIp, p.CidrIpv4, p.CidrIpv6}, []string(nil)
	for _, r := range p.IpRanges {
		sources = append(sources, r.CidrIp)
	}
	for _, r := range p.Ipv6Ranges {
		sources = append(sources, r.CidrIpv6)
	}
	if p.FromPort != nil && p.ToPort != nil {
		ports = []string{strconv.Itoa(*p.FromPort) + "-" + strconv.Itoa(*p.ToPort)}
	}
	if !awsPorts(p.IpProtocol, ports) {
		sources = nil
	}
	for _, i := range inner {
		sources = append(sources, i.remoteAccess()...)
	}
	return sources
}

// awsPorts ignores the ports of a rule for all protocols, as AWS does.
func awsPorts(protocol string, ports []string) bool {
	if protocol == "-1" || strings.EqualFold(protocol, "all") {
		ports = nil
	}
	return remoteAccessPorts(protocol, ports)
}

func awsRemoteAccess(c clientCall) (sources []string) {
	if awsPorts(strings.Join(c.values("--protocol"), ""), c.values("--port")) {
		sources = c.values("--cidr")
	}
	for _, option := range []string{"--ip-permissions", "--security-group-rules", "--cli-input-json"} {
		words := c.values(option)
		if len(words) == 1 {
			words[0] = c.fileInput(words[0])
		}
		if len(words) > 0 && strings.IndexAny(strings.TrimSpace(words[0]), "[{") == 0 {
			words, sources = nil, append(sources, awsJSONPermission(words[0]).remoteAccess()...)
		}
		for _, w := range words {
			sources = append(sources, awsShorthandPermission(w).remoteAccess()...)
		}
	}
	return sources
}

// maxInputFile bounds a file that a call takes its options from.
const maxInputFile = 256 << 10

// fileInput is the text that an option takes from a file, or the value itself
// when it names none. The text is empty for a file that cannot be read, and for
// one that the same command can write before the call.
func (c clientCall) fileInput(value string) string {
	name, ok := strings.CutPrefix(value, "file://")
	if !ok {
		return value
	}
	name = strings.ReplaceAll(name, `\`, "/")
	absolute := strings.HasPrefix(name, "/") || len(name) > 2 && name[1] == ':' && name[2] == '/'
	if slices.ContainsFunc(c.written, func(w string) bool { return strings.Contains(w, path.Base(name)) }) || !absolute && c.folder == "" {
		return ""
	}
	if !absolute {
		name = strings.TrimRight(strings.ReplaceAll(c.folder, `\`, "/"), "/") + "/" + name
	}
	return fixtureroot.ReadText(name, maxInputFile)
}

// awsJSONPermission reads a list of entries, or one object.
func awsJSONPermission(text string) (p awsPermission) {
	// Windows shells need a backslash before each quote.
	for _, t := range []string{text, strings.ReplaceAll(text, `\"`, `"`)} {
		p = awsPermission{}
		if json.Unmarshal([]byte(t), &p.IpPermissions) == nil || json.Unmarshal([]byte(t), &p) == nil {
			return p
		}
	}
	return awsPermission{}
}

var awsShorthandField = regexp.MustCompile(`(\w+)=["']?([^,\[\]{}"']+)`)

// awsShorthandPermission reads the Key=value form. One word is one entry, so
// every field in it belongs together at any depth.
func awsShorthandPermission(word string) (p awsPermission) {
	for _, m := range awsShorthandField.FindAllStringSubmatch(word, -1) {
		switch key, value := m[1], strings.TrimSpace(m[2]); key {
		case "IpProtocol":
			p.IpProtocol = value
		case "FromPort", "ToPort":
			if n, err := strconv.Atoi(value); err == nil && key == "FromPort" {
				p.FromPort = &n
			} else if err == nil {
				p.ToPort = &n
			}
		case "CidrIp", "CidrIpv4":
			p.IpRanges = append(p.IpRanges, struct{ CidrIp string }{value})
		case "CidrIpv6":
			p.Ipv6Ranges = append(p.Ipv6Ranges, struct{ CidrIpv6 string }{value})
		}
	}
	return p
}

// gcloudRemoteAccess reads a rule that allows traffic. A new rule without a
// source allows every address. An update shows only what it changes.
func gcloudRemoteAccess(c clientCall, create bool) []string {
	if c.is("--action", "DENY") || !gcloudAllows(c, append(c.values("--allow"), c.values("--rules")...)) {
		return nil
	}
	sources := listed(c.values("--source-ranges"))
	if create && len(sources) == 0 && len(c.values("--source-tags")) == 0 && len(c.values("--source-service-accounts")) == 0 {
		return []string{anyone}
	}
	return sources
}

// gcloudPolicyRemoteAccess reads a rule of a firewall policy. The rule has to
// name its action and its source.
func gcloudPolicyRemoteAccess(c clientCall) []string {
	if !c.is("--action", "allow") || !gcloudAllows(c, c.values("--layer4-configs")) {
		return nil
	}
	return listed(c.values("--src-ip-ranges"))
}

// gcloudAllows reports an active rule for incoming traffic whose protocols and
// ports include a remote access port.
func gcloudAllows(c clientCall, rules []string) bool {
	if c.is("--direction", "EGRESS") || c.is("--direction", "OUT") || c.has("--disabled") {
		return false
	}
	return slices.ContainsFunc(listed(rules), func(rule string) bool {
		protocol, ports, _ := strings.Cut(rule, ":")
		return remoteAccessPorts(protocol, []string{ports})
	})
}

// azureRemoteAccess reads a rule that allows traffic. A new rule without a
// source allows every address, and without a port it opens port 80.
func azureRemoteAccess(c clientCall, create bool) []string {
	ports := c.values("--destination-port-ranges", "--destination-port-range")
	if c.is("--access", "Deny") || c.is("--direction", "Outbound") || len(ports) == 0 || !remoteAccessPorts(strings.Join(c.values("--protocol"), ""), ports) {
		return nil
	}
	sources := listed(c.values("--source-address-prefixes", "--source-address-prefix"))
	if create && len(sources) == 0 && len(c.values("--source-asgs")) == 0 || slices.ContainsFunc(sources, func(s string) bool {
		return s == "*" || strings.EqualFold(s, "Internet") || strings.EqualFold(s, "Any")
	}) {
		return []string{anyone}
	}
	return sources
}
