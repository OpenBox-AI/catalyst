package hookflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/pii"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// The native hook has no registry of trusted external receivers. Direct
// loopback is local; a remote or unresolved receiver has no trust grant.
func localPIIReceiver(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip, err := netip.ParseAddr(host)
	return host == "localhost" || err == nil && ip.Unmap().IsLoopback()
}

type piiTransfer struct {
	root   string
	reason string
	// finding is the stable identifier of the denial: personal data found
	// in the payload, or a payload that could not be verified.
	finding string
	// destination names where the payload goes, by host only, never by the
	// payload or a path that could carry it.
	destination string
	files       map[string][32]byte
	bytesLeft   int64
}

// Stable identifiers of a privacy transfer finding.
const (
	privacyPersonalData        = "privacy/personal-data"
	privacyUnverifiedPayload   = "privacy/unverified-payload"
	unnamedTransferDestination = "an unnamed destination"
)

// setDestination names the first remote receiver by its host. A host that
// itself looks like personal data is not named.
func (p *piiTransfer) setDestination(ctx context.Context, raw string) {
	if p.destination != "" {
		return
	}
	p.destination = unnamedTransferDestination
	u, err := url.Parse(raw)
	if err != nil {
		return
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || len(host) > 120 || len((&pii.Check{}).Evaluate(ctx, check.Input{Prompt: host})) != 0 {
		return
	}
	p.destination = host
}

func (p *piiTransfer) to() string {
	if p.destination == "" {
		return unnamedTransferDestination
	}
	return p.destination
}

const transferScanLimit = 512 << 10

func (p *piiTransfer) inspect(ctx context.Context, text string) {
	if text == "" {
		return
	}
	if len(text) > transferScanLimit {
		p.unverified()
		return
	}
	hits := (&pii.Check{}).Evaluate(ctx, check.Input{Prompt: text})
	if len(hits) > 0 {
		p.finding = privacyPersonalData
		p.reason = "This action would send personal data (" + hits[0].Title + ") to an untrusted destination: " + p.to() + "."
	}
}

func (p *piiTransfer) readPayload(rel string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(p.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return devconfig.ReadRegularInRoot(root, rel, limit)
}

func (p *piiTransfer) inspectFile(ctx context.Context, cwd, path string) {
	if len(p.files) >= 64 {
		p.unverified()
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	rel, err := filepath.Rel(p.root, path)
	if err != nil || !filepath.IsLocal(rel) {
		p.unverified()
		return
	}
	data, err := p.readPayload(rel, p.bytesLeft)
	if err != nil {
		p.unverified()
		return
	}
	p.bytesLeft -= int64(len(data))
	if p.files == nil {
		p.files = make(map[string][32]byte)
	}
	p.files[rel] = sha256.Sum256(data)
	p.inspect(ctx, string(data))
}

func (p *piiTransfer) unverified() {
	if p.reason != "" {
		return
	}
	p.finding = privacyUnverifiedPayload
	p.reason = "Catalyst could not verify the upload payload for personal data before sending it to an untrusted destination: " + p.to() + "."
}

func (p *piiTransfer) current() bool {
	for path, sum := range p.files {
		data, err := p.readPayload(path, transferScanLimit)
		if err != nil || sha256.Sum256(data) != sum {
			return false
		}
	}
	return true
}

func (p *piiTransfer) inspectStdin(ctx context.Context, c shellcmd.Call) {
	if c.PipeFrom != nil {
		switch c.PipeFrom.Name {
		case "echo", "printf":
			if !c.PipeFrom.Literal {
				p.unverified()
				return
			}
			p.inspect(ctx, strings.Join(c.PipeFrom.Argv[1:], " "))
		case "cat":
			if len(c.PipeFrom.Operands) == 0 {
				p.inspectStdin(ctx, *c.PipeFrom)
				return
			}
			for _, path := range c.PipeFrom.Operands {
				p.inspectFile(ctx, c.PipeFrom.Cwd, path)
			}
		default:
			p.unverified()
		}
	} else if c.Heredoc != "" {
		p.inspect(ctx, c.Heredoc)
	} else {
		for _, r := range c.Redirects {
			switch r.Op {
			case "<<<":
				p.inspect(ctx, r.Target)
				return
			case "<":
				p.inspectFile(ctx, c.Cwd, r.Target)
				return
			}
		}
		p.unverified()
	}
}

func (p *piiTransfer) inspectCall(ctx context.Context, c shellcmd.Call) {
	if c.Name != "curl" && c.Name != "wget" {
		return
	}
	targets := append(append([]string(nil), c.Operands...), c.FlagArgs["url"]...)
	remote := len(targets) == 0 || c.Flags["location"] || c.Flags["proxy"] || c.Flags["connect-to"] || c.Flags["resolve"] || c.Flags["config"]
	for _, target := range targets {
		if !localPIIReceiver(target) {
			remote = true
		}
	}
	if c.Name == "wget" && len(c.FlagArgs["post-data"])+len(c.FlagArgs["post-file"])+len(c.FlagArgs["body-data"])+len(c.FlagArgs["body-file"]) > 0 {
		remote = true
	} // wget follows redirects by default.
	if !remote {
		return
	}
	for _, target := range targets {
		if !localPIIReceiver(target) {
			p.setDestination(ctx, target)
		}
	}
	if c.Flags["config"] && p.destination == "" {
		p.destination = "a destination set in a curl config file"
	}
	if c.Flags["config"] {
		p.unverified()
	}
	for _, target := range targets {
		u, err := url.PathUnescape(target)
		if err == nil {
			p.inspect(ctx, u)
		}
		p.inspect(ctx, target)
	}
	for _, flag := range strings.Fields("data data-raw data-ascii data-binary data-urlencode json form form-string header cookie user referer user-agent post-data body-data upload-file post-file body-file") {
		for index, value := range c.FlagArgs[flag] {
			if !c.FlagArgLiteral(flag, index) {
				p.unverified()
				continue
			}
			file := ""
			switch flag {
			case "upload-file", "post-file", "body-file":
				file = value
			case "data", "data-ascii", "data-binary", "json", "header":
				if strings.HasPrefix(value, "@") {
					file = value[1:]
				}
			case "cookie":
				if !strings.Contains(value, "=") {
					file = value
				}
			case "data-urlencode":
				if !strings.Contains(value, "=") {
					_, file, _ = strings.Cut(value, "@")
				}
			case "form":
				_, field, _ := strings.Cut(value, "=")
				if strings.HasPrefix(field, "@") || strings.HasPrefix(field, "<") {
					file, _, _ = strings.Cut(field[1:], ";")
				}
			}
			switch file {
			case "-":
				p.inspectStdin(ctx, c)
			case "":
				p.inspect(ctx, value)
				if decoded, err := url.QueryUnescape(value); err == nil && decoded != value {
					p.inspect(ctx, decoded)
				}
			default:
				p.inspectFile(ctx, c.Cwd, file)
			}
		}
	}
}

func inspectPIITransfer(ctx context.Context, in check.Input, root string) piiTransfer {
	p := piiTransfer{root: root, bytesLeft: transferScanLimit}
	if in.Kind == check.KindShell {
		if cmd, ok := shellcmd.FromToolInput(in.Input); ok {
			for _, c := range shellcmd.Parse(cmd, in.Cwd, in.Home).Calls {
				p.inspectCall(ctx, c)

			}
		}
		return p
	}
	// Structured HTTP tools carry their request payload separately from local
	// arguments. Inspect only fields sent to the named receiver.
	var req map[string]json.RawMessage
	if in.Kind == check.KindFileWrite || json.Unmarshal(in.Input, &req) != nil {
		return p
	}
	switch strings.ToLower(in.ToolName) {
	case "send_email", "send_mail", "send_message", "post_message", "chat_post_message", "chat_postmessage":
		// Recipients can be personal data themselves: they are not named.
		p.destination = "a message recipient"
		for _, key := range []string{"to", "cc", "bcc", "subject", "body", "text", "message", "content", "blocks", "attachments"} {
			p.inspectJSON(ctx, req[key])
		}
		return p
	}
	var dest string
	if json.Unmarshal(req["url"], &dest) != nil || dest == "" || localPIIReceiver(dest) {
		return p
	}
	u, err := url.Parse(dest)
	if err != nil || u.Host == "" {
		return p
	}
	p.setDestination(ctx, dest)
	for _, k := range []string{"body", "data", "json", "headers", "params", "query"} {
		p.inspectJSON(ctx, req[k])
	}
	if decoded, err := url.PathUnescape(dest); err == nil {
		p.inspect(ctx, decoded)
	}
	return p
}

// Scan decoded transmitted strings, object keys and numbers. Cap the whole
// field before decoding so an oversized body cannot silently pass unchecked.
func (p *piiTransfer) inspectJSON(ctx context.Context, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	if len(raw) > transferScanLimit {
		p.unverified()
		return
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	for {
		token, err := d.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			p.unverified()
			return
		}
		switch v := token.(type) {
		case string:
			p.inspect(ctx, v)
		case json.Number:
			p.inspect(ctx, v.String())
		}
	}
}
