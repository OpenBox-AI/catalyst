package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
	"go.yaml.in/yaml/v3"
)

const (
	semgrepPackLimit = 16 << 20
	semgrepTimeLimit = 60 * time.Second
)

func scanContext(deep bool) (context.Context, context.CancelFunc) {
	if deep {
		return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	}
	return context.WithCancel(context.Background())
}

func configureSemgrepScan(src *systemscan.Sources) {
	src.StructuralScanRequested = true
	binary, err := exec.LookPath("semgrep")
	if err != nil || !filepath.IsAbs(binary) {
		return
	}
	audit, err := readLocalSemgrepPack(os.Getenv("OPENBOX_SEMGREP_SECURITY_AUDIT_RULES"))
	if err != nil {
		return
	}
	secrets, err := readLocalSemgrepPack(os.Getenv("OPENBOX_SEMGREP_SECRETS_RULES"))
	if err != nil {
		return
	}
	auditHash, secretsHash := sha256.Sum256(audit), sha256.Sum256(secrets)
	src.StructuralRules = &systemscan.StructuralRules{
		SecurityAuditSHA256: hex.EncodeToString(auditHash[:]),
		SecretsSHA256:       hex.EncodeToString(secretsHash[:]),
	}
	src.StructuralScan = func(ctx context.Context, files []systemscan.SourceFile) ([]systemscan.StructuralHit, bool) {
		return runLocalSemgrep(ctx, binary, audit, secrets, files)
	}
}

func readLocalSemgrepPack(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("no local rule pack")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > semgrepPackLimit {
		return nil, errors.New("local rule pack unavailable")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("local rule pack changed")
	}
	raw, err := io.ReadAll(io.LimitReader(file, semgrepPackLimit+1))
	var pack struct{ Rules []yaml.Node }
	if err != nil || len(raw) > semgrepPackLimit || yaml.Unmarshal(raw, &pack) != nil || len(pack.Rules) == 0 {
		return nil, errors.New("invalid local rule pack")
	}
	return raw, nil
}

func runLocalSemgrep(ctx context.Context, binary string, audit, secrets []byte, files []systemscan.SourceFile) ([]systemscan.StructuralHit, bool) {
	if len(files) == 0 {
		return nil, true
	}
	ctx, cancel := context.WithTimeout(ctx, semgrepTimeLimit)
	defer cancel()
	work, err := os.MkdirTemp("", "openbox-semgrep-")
	if err != nil {
		return nil, false
	}
	defer os.RemoveAll(work)
	target := filepath.Join(work, "files")
	known := make(map[string]int, len(files))
	for _, file := range files {
		if ctx.Err() != nil || !filepath.IsLocal(filepath.FromSlash(file.RelativePath)) {
			return nil, false
		}
		path := filepath.Join(target, filepath.FromSlash(file.RelativePath))
		if os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, file.Content, 0o600) != nil {
			return nil, false
		}
		known[filepath.Clean(path)] = 1 + bytes.Count(file.Content, []byte{'\n'})
	}

	auditPath, secretsPath := filepath.Join(work, "security-audit.yaml"), filepath.Join(work, "secrets.yaml")
	if os.WriteFile(auditPath, audit, 0o600) != nil || os.WriteFile(secretsPath, secrets, 0o600) != nil {
		return nil, false
	}
	cmd := exec.CommandContext(ctx, binary, "scan", "--json", "--oss-only", "--metrics=off", "--disable-version-check",
		"--config", auditPath, "--config", secretsPath, "--no-git-ignore", "--jobs=2",
		"--max-memory=512", "--timeout=60", "--max-target-bytes=1000000", target)
	cmd.Dir = work
	cmd.Env = []string{"HOME=" + work, "XDG_CONFIG_HOME=" + work, "XDG_CACHE_HOME=" + work,
		"PATH=" + os.Getenv("PATH"), "PYTHONUTF8=1", "SEMGREP_SETTINGS_FILE=" + filepath.Join(work, "settings.yml")}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "USERPROFILE="+work, "SYSTEMROOT="+os.Getenv("SYSTEMROOT"))
	}
	prepareSemgrepProcess(cmd)
	cmd.WaitDelay = 500 * time.Millisecond
	out := &boundedScanBuffer{limit: 8 << 20}
	cmd.Stdout, cmd.Stderr = out, io.Discard
	if err := cmd.Run(); err != nil {
		return nil, false
	}
	return parseSemgrepScan(out.Bytes(), work, target, known)
}

type boundedScanBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedScanBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, errors.New("Semgrep report exceeded output limit")
	}
	return b.Buffer.Write(p)
}

var semgrepRuleSuffix = regexp.MustCompile(`[^A-Z0-9_-]`)

func parseSemgrepScan(raw []byte, work, target string, known map[string]int) ([]systemscan.StructuralHit, bool) {
	var result struct {
		Errors       []json.RawMessage
		SkippedRules []json.RawMessage `json:"skipped_rules"`
		Results      []struct {
			CheckID string `json:"check_id"`
			Path    string
			Start   struct{ Line int }
			Extra   struct {
				Severity string
				Metadata struct{ Severity string }
			}
		}
	}
	if json.Unmarshal(raw, &result) != nil || result.Results == nil {
		return nil, false
	}
	seen := make(map[string]bool)
	complete := len(result.Errors) == 0 && len(result.SkippedRules) == 0
	var hits []systemscan.StructuralHit
	for _, match := range result.Results {
		path := match.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(work, path)
		}
		path = filepath.Clean(path)
		line := match.Start.Line
		if match.CheckID == "" || line <= 0 || line > known[path] {
			complete = false
			continue
		}
		relative, err := filepath.Rel(target, path)
		if err != nil || !filepath.IsLocal(relative) {
			complete = false
			continue
		}
		key := match.CheckID + "\x00" + path + "\x00" + strconv.Itoa(line)
		if seen[key] {
			continue
		}
		seen[key] = true
		suffix := match.CheckID[strings.LastIndexByte(match.CheckID, '.')+1:]
		suffix = semgrepRuleSuffix.ReplaceAllString(strings.ToUpper(suffix), "-")
		id := fmt.Sprintf("SAST-%s-%d", suffix[:min(30, len(suffix))], line)
		hits = append(hits, systemscan.StructuralHit{
			RelativePath: filepath.ToSlash(relative), RuleID: id,
			Title: "Semgrep rule " + id, Line: line,
			Severity: semgrepScanSeverity(match.Extra.Severity, match.Extra.Metadata.Severity),
		})
	}
	return hits, complete
}

func semgrepScanSeverity(severity, metadata string) systemscan.Severity {
	switch strings.ToLower(metadata) {
	case "critical", "high", "medium", "low":
		return systemscan.Severity(strings.ToLower(metadata))
	}
	switch strings.ToUpper(severity) {
	case "ERROR":
		return systemscan.High
	case "WARNING":
		return systemscan.Medium
	default:
		return systemscan.Low
	}
}
