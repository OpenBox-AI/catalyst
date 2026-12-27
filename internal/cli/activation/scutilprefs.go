package activation

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	scutilPath             = "/usr/sbin/scutil"
	scutilPrefsTimeout     = 10 * time.Second
	maxSCUtilSessionInput  = 64 << 10
	maxSCUtilSessionOutput = 1 << 20
	maxSCUtilInputLine     = 2048
	maxSCUtilOutputLine    = 64 << 10
	maxNetworkServices     = 256
)

const (
	networkServicesPath = "/NetworkServices"
	interfacePathName   = "Interface"
	proxiesPathName     = "Proxies"
	proxyURLKey         = "ProxyAutoConfigURLString"
	proxyEnableKey      = "ProxyAutoConfigEnable"
	serviceNameKey      = "UserDefinedName"
	deviceNameKey       = "DeviceName"
)

// VPN services can use reverse-DNS identifiers. Keep each scutil argument
// a single path component with no empty labels or relative path segments.
var serviceIDRE = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*$`)
var currentSetServicesRE = regexp.MustCompile(`^/Sets/[A-Za-z0-9-]+/Network/Service$`)

// scutilPrefsSession is the bounded, injectable stdin session used for the
// one operation networksetup cannot express: removing an auto-proxy URL key.
// It keeps SCPreferences locked from the ownership check through commit and
// read-back. The ordinary Runner remains the seam for every one-shot command.
type scutilPrefsSession interface {
	list(path string) ([]string, error)
	get(path string) ([]byte, error)
	lock() error
	stageProxyURLAbsent(path string, enabled bool) ([]byte, error)
	commitApplyAndGet(path string) ([]byte, error)
	close() error
}

type openSCUtilPrefsSessionFunc func(ctx context.Context, alreadyRoot bool) (scutilPrefsSession, error)

var openSCUtilPrefsSessionFn openSCUtilPrefsSessionFunc = openExecSCUtilPrefsSession

type execSCUtilPrefsSession struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	output    io.ReadCloser
	stdout    *bufio.Reader
	inputN    int
	outputN   int
	locked    bool
	closed    bool
	waited    bool
	startName string
	startArgs []string
}

func openExecSCUtilPrefsSession(ctx context.Context, alreadyRoot bool) (scutilPrefsSession, error) {
	name, args := scutilPrefsCommand(alreadyRoot)
	cmd := exec.CommandContext(ctx, name, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("activation: opening scutil stdin: %w", err)
	}
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("activation: opening scutil output: %w", err)
	}
	cmd.Stdout, cmd.Stderr = writePipe, writePipe
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = readPipe.Close()
		_ = writePipe.Close()
		return nil, fmt.Errorf("activation: starting %s %s: %w", name, strings.Join(args, " "), err)
	}
	_ = writePipe.Close()
	return &execSCUtilPrefsSession{
		cmd:       cmd,
		stdin:     stdin,
		output:    readPipe,
		stdout:    bufio.NewReaderSize(readPipe, maxSCUtilOutputLine),
		startName: name,
		startArgs: args,
	}, nil
}

func scutilPrefsCommand(alreadyRoot bool) (string, []string) {
	if alreadyRoot {
		return scutilPath, []string{"--prefs"}
	}
	return systemToolPaths["sudo"], []string{"-n", scutilPath, "--prefs"}
}

func (s *execSCUtilPrefsSession) list(path string) ([]string, error) {
	if path != networkServicesPath && !currentSetServicesRE.MatchString(path) {
		if err := validateSCPreferencesReadPath(path); err != nil || strings.Count(strings.TrimPrefix(path, networkServicesPath+"/"), "/") != 0 {
			return nil, fmt.Errorf("activation: refusing to list unexpected preferences path %q", path)
		}
	}
	preamble, marker, err := s.request("list " + path + "\nd.init\nd.show\n")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(marker)) != "<dictionary> {\n}" {
		return nil, fmt.Errorf("activation: scutil returned a non-empty list marker")
	}
	return parseSCUtilPathList(preamble, path)
}

func (s *execSCUtilPrefsSession) get(path string) ([]byte, error) {
	if err := validateSCPreferencesReadPath(path); err != nil {
		return nil, err
	}
	preamble, dict, err := s.request("d.init\nget " + path + "\nd.show\n")
	if err != nil {
		return nil, err
	}
	if diagnostic := strings.TrimSpace(string(preamble)); diagnostic != "" {
		return nil, fmt.Errorf("activation: scutil diagnostic output: %s", diagnostic)
	}
	return dict, nil
}

func (s *execSCUtilPrefsSession) lock() error {
	if s.locked {
		return fmt.Errorf("activation: scutil preferences are already locked")
	}
	preamble, marker, err := s.request("lock\nd.init\nd.show\n")
	if err != nil {
		return err
	}
	if diagnostic := strings.TrimSpace(string(preamble)); diagnostic != "" {
		return fmt.Errorf("activation: scutil could not lock preferences: %s", diagnostic)
	}
	if strings.TrimSpace(string(marker)) != "<dictionary> {\n}" {
		return fmt.Errorf("activation: scutil returned a non-empty lock marker")
	}
	s.locked = true
	return nil
}

func (s *execSCUtilPrefsSession) stageProxyURLAbsent(path string, enabled bool) ([]byte, error) {
	if !s.locked {
		return nil, fmt.Errorf("activation: refusing to update unlocked preferences")
	}
	if err := validateProxyPreferencesPath(path); err != nil {
		return nil, err
	}
	script := strings.Join([]string{
		"d.remove " + proxyURLKey,
		"d.remove " + proxyEnableKey,
		"d.add " + proxyEnableKey + " # " + strconv.Itoa(boolInt(enabled)),
		"set " + path,
		"d.init",
		"get " + path,
		"d.show",
		"",
	}, "\n")
	preamble, dict, err := s.request(script)
	if err != nil {
		return nil, err
	}
	if diagnostic := strings.TrimSpace(string(preamble)); diagnostic != "" {
		return nil, fmt.Errorf("activation: scutil diagnostic output: %s", diagnostic)
	}
	return dict, nil
}

func (s *execSCUtilPrefsSession) commitApplyAndGet(path string) ([]byte, error) {
	if !s.locked {
		return nil, fmt.Errorf("activation: refusing to commit unlocked preferences")
	}
	if err := validateProxyPreferencesPath(path); err != nil {
		return nil, err
	}
	script := strings.Join([]string{
		"commit",
		"apply",
		"d.init",
		"get " + path,
		"d.show",
		"",
	}, "\n")
	preamble, dict, err := s.request(script)
	if err != nil {
		return nil, err
	}
	if diagnostic := strings.TrimSpace(string(preamble)); diagnostic != "" {
		return nil, fmt.Errorf("activation: scutil diagnostic output: %s", diagnostic)
	}
	return dict, nil
}

func (s *execSCUtilPrefsSession) close() error {
	if s.closed {
		return nil
	}
	var errs []error
	script := "d.init\nd.show\nquit\n"
	if s.locked {
		script = "unlock\n" + script
	}
	if err := s.write(script); err != nil {
		errs = append(errs, err)
	} else {
		preamble, marker, err := s.readResponse()
		if err != nil {
			errs = append(errs, err)
		} else {
			if diagnostic := strings.TrimSpace(string(preamble)); diagnostic != "" {
				errs = append(errs, fmt.Errorf("activation: scutil diagnostic output while closing: %s", diagnostic))
			}
			if strings.TrimSpace(string(marker)) != "<dictionary> {\n}" {
				errs = append(errs, fmt.Errorf("activation: scutil returned a non-empty close marker"))
			}
		}
	}
	if err := s.stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		errs = append(errs, fmt.Errorf("activation: closing scutil stdin: %w", err))
	}
	if tail, err := s.readTail(); err != nil {
		errs = append(errs, err)
	} else if diagnostic := strings.TrimSpace(string(tail)); diagnostic != "" {
		errs = append(errs, fmt.Errorf("activation: scutil diagnostic output after close: %s", diagnostic))
	}
	if err := s.wait(); err != nil {
		errs = append(errs, err)
	}
	if err := s.output.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		errs = append(errs, fmt.Errorf("activation: closing scutil output: %w", err))
	}
	s.closed = true
	return errors.Join(errs...)
}

func (s *execSCUtilPrefsSession) request(script string) ([]byte, []byte, error) {
	if err := s.write(script); err != nil {
		return nil, nil, err
	}
	return s.readResponse()
}

func (s *execSCUtilPrefsSession) write(script string) error {
	if s.closed {
		return fmt.Errorf("activation: scutil preferences session is closed")
	}
	if len(script) == 0 || !strings.HasSuffix(script, "\n") {
		return fmt.Errorf("activation: invalid scutil input framing")
	}
	for _, line := range strings.Split(strings.TrimSuffix(script, "\n"), "\n") {
		if len(line) > maxSCUtilInputLine {
			return fmt.Errorf("activation: scutil input line exceeds %d bytes", maxSCUtilInputLine)
		}
	}
	if s.inputN+len(script) > maxSCUtilSessionInput {
		return fmt.Errorf("activation: scutil input exceeds %d bytes", maxSCUtilSessionInput)
	}
	s.inputN += len(script)
	if _, err := io.WriteString(s.stdin, script); err != nil {
		return fmt.Errorf("activation: writing scutil input: %w", err)
	}
	return nil
}

func (s *execSCUtilPrefsSession) readResponse() ([]byte, []byte, error) {
	var preamble, dict bytes.Buffer
	depth := 0
	for {
		line, err := s.readLine()
		if err != nil {
			return nil, nil, err
		}
		trimmed := strings.TrimSpace(string(line))
		if depth == 0 {
			if trimmed != "<dictionary> {" {
				_, _ = preamble.Write(line)
				continue
			}
			depth = 1
			_, _ = dict.Write(line)
			continue
		}
		_, _ = dict.Write(line)
		switch {
		case trimmed == "}":
			depth--
		case strings.HasSuffix(trimmed, "<dictionary> {") || strings.HasSuffix(trimmed, "<array> {"):
			depth++
		}
		if depth == 0 {
			return preamble.Bytes(), dict.Bytes(), nil
		}
	}
}

func (s *execSCUtilPrefsSession) readLine() ([]byte, error) {
	line, err := s.stdout.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, fmt.Errorf("activation: scutil output line exceeds %d bytes", maxSCUtilOutputLine)
	}
	if len(line) > 0 {
		s.outputN += len(line)
		if s.outputN > maxSCUtilSessionOutput {
			return nil, fmt.Errorf("activation: scutil output exceeds %d bytes", maxSCUtilSessionOutput)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("activation: reading scutil output: %w", err)
	}
	return line, nil
}

func (s *execSCUtilPrefsSession) readTail() ([]byte, error) {
	remaining := maxSCUtilSessionOutput - s.outputN
	if remaining < 0 {
		remaining = 0
	}
	tail, err := io.ReadAll(io.LimitReader(s.stdout, int64(remaining+1)))
	if err != nil {
		return nil, fmt.Errorf("activation: reading final scutil output: %w", err)
	}
	s.outputN += len(tail)
	if s.outputN > maxSCUtilSessionOutput {
		return nil, fmt.Errorf("activation: scutil output exceeds %d bytes", maxSCUtilSessionOutput)
	}
	return tail, nil
}

func (s *execSCUtilPrefsSession) wait() error {
	if s.waited {
		return nil
	}
	s.waited = true
	if err := s.cmd.Wait(); err != nil {
		return fmt.Errorf("activation: %s %s failed: %w", s.startName, strings.Join(s.startArgs, " "), err)
	}
	return nil
}

func parseSCUtilPathList(raw []byte, prefix string) ([]string, error) {
	var paths []string
	for _, line := range splitLines(raw) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "no paths." {
			continue
		}
		const separator = " = "
		parts := strings.SplitN(trimmed, separator, 2)
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "path [") || !strings.HasSuffix(parts[0], "]") {
			return nil, fmt.Errorf("activation: unexpected scutil list output %q", line)
		}
		index := strings.TrimSuffix(strings.TrimPrefix(parts[0], "path ["), "]")
		if _, err := strconv.Atoi(index); err != nil {
			return nil, fmt.Errorf("activation: unexpected scutil list index %q", index)
		}
		path := parts[1]
		if !strings.HasPrefix(path, prefix+"/") {
			return nil, fmt.Errorf("activation: scutil listed unexpected preferences path %q", path)
		}
		id := strings.TrimPrefix(path, prefix+"/")
		if !serviceIDRE.MatchString(id) {
			return nil, fmt.Errorf("activation: scutil listed invalid network service id %q", id)
		}
		paths = append(paths, path)
		if len(paths) > maxNetworkServices {
			return nil, fmt.Errorf("activation: scutil listed more than %d network services", maxNetworkServices)
		}
	}
	return paths, nil
}

func validateSCPreferencesReadPath(path string) error {
	if path == "/" {
		return nil
	}
	if !strings.HasPrefix(path, networkServicesPath+"/") {
		return fmt.Errorf("activation: refusing unexpected preferences path %q", path)
	}
	rest := strings.TrimPrefix(path, networkServicesPath+"/")
	parts := strings.Split(rest, "/")
	if len(parts) < 1 || len(parts) > 2 || !serviceIDRE.MatchString(parts[0]) {
		return fmt.Errorf("activation: refusing invalid preferences path %q", path)
	}
	if len(parts) == 2 && parts[1] != proxiesPathName && parts[1] != interfacePathName {
		return fmt.Errorf("activation: refusing invalid preferences path %q", path)
	}
	return nil
}

func validateProxyPreferencesPath(path string) error {
	if err := validateSCPreferencesReadPath(path); err != nil {
		return err
	}
	rest := strings.TrimPrefix(path, networkServicesPath+"/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[1] != proxiesPathName {
		return fmt.Errorf("activation: refusing non-proxy preferences path %q", path)
	}
	return nil
}

func parseSCUtilScalars(raw []byte) (map[string]string, error) {
	lines := splitLines(raw)
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "<dictionary> {" {
		return nil, fmt.Errorf("activation: scutil did not return a dictionary")
	}
	values := make(map[string]string)
	depth := 1
	closed := false
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "}" {
			depth--
			if depth == 0 {
				closed = true
				break
			}
			continue
		}
		if depth == 1 {
			if parts := strings.SplitN(trimmed, " : ", 2); len(parts) == 2 {
				if _, duplicate := values[parts[0]]; duplicate {
					return nil, fmt.Errorf("activation: scutil returned duplicate key %q", parts[0])
				}
				values[parts[0]] = parts[1]
			}
		}
		if strings.HasSuffix(trimmed, "<dictionary> {") || strings.HasSuffix(trimmed, "<array> {") {
			depth++
		}
	}
	if !closed {
		return nil, fmt.Errorf("activation: scutil returned an unterminated dictionary")
	}
	return values, nil
}

type proxyPreferenceState struct {
	ScopeState
	enablePresent bool
}

func parseProxyPreferences(service string, raw []byte) (proxyPreferenceState, error) {
	values, err := parseSCUtilScalars(raw)
	if err != nil {
		return proxyPreferenceState{}, err
	}
	state := proxyPreferenceState{ScopeState: ScopeState{Service: service}}
	if value, ok := values[proxyURLKey]; ok {
		state.URLPresent, state.URL = true, value
	}
	if value, ok := values[proxyEnableKey]; ok {
		state.enablePresent = true
		switch strings.ToLower(value) {
		case "0", "false", "no":
			state.Enabled = false
		case "1", "true", "yes":
			state.Enabled = true
		default:
			return proxyPreferenceState{}, fmt.Errorf("activation: scutil returned invalid %s value %q", proxyEnableKey, value)
		}
	}
	return state, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

type resolvedNetworkService struct {
	path       string
	device     string
	usedDevice bool
}

// restoreAbsentProxyURLDarwin removes the URL key that networksetup cannot
// remove. Service resolution is rechecked while SCPreferences is locked, the
// OpenBox URL is checked again under that lock, and the committed dictionary
// is read back before the session is released.
func restoreAbsentProxyURLDarwin(ctx context.Context, run Runner, sc ProxyScope, ownedPACURL string, alreadyRoot bool) (retErr error) {
	device, err := networkServiceDeviceDarwin(ctx, run, sc.Service)
	if err != nil {
		return err
	}
	sessionCtx, cancel := context.WithTimeout(ctx, scutilPrefsTimeout)
	defer cancel()
	session, err := openSCUtilPrefsSessionFn(sessionCtx, alreadyRoot)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if closed {
			return
		}
		if closeErr := session.close(); retErr == nil {
			retErr = closeErr
		}
	}()

	if err := session.lock(); err != nil {
		return err
	}
	resolved, err := resolveNetworkService(session, sc.Service, device)
	if err != nil {
		return err
	}

	proxyPath := resolved.path + "/" + proxiesPathName
	beforeRaw, err := session.get(proxyPath)
	if err != nil {
		return fmt.Errorf("activation: reading locked proxy preferences for %s: %w", sc.Service, err)
	}
	before, err := parseProxyPreferences(sc.Service, beforeRaw)
	if err != nil {
		return err
	}
	if !before.URLPresent || before.URL != ownedPACURL {
		return fmt.Errorf("activation: the locked auto-proxy URL for %s is not OpenBox's; refusing to overwrite drift", sc.Service)
	}

	afterRaw, err := session.stageProxyURLAbsent(proxyPath, sc.PriorEnabled)
	if err != nil {
		return fmt.Errorf("activation: updating proxy preferences for %s: %w", sc.Service, err)
	}
	after, err := parseProxyPreferences(sc.Service, afterRaw)
	if err != nil {
		return err
	}
	if after.URLPresent || !after.enablePresent || after.Enabled != sc.PriorEnabled {
		return fmt.Errorf("activation: scutil staged read-back did not confirm the prior proxy state for %s (url=%q present=%v enabled=%v)",
			sc.Service, after.URL, after.URLPresent, after.Enabled)
	}
	committedRaw, err := session.commitApplyAndGet(proxyPath)
	if err != nil {
		return fmt.Errorf("activation: committing proxy preferences for %s: %w", sc.Service, err)
	}
	committed, err := parseProxyPreferences(sc.Service, committedRaw)
	if err != nil {
		return err
	}
	if committed.URLPresent || !committed.enablePresent || committed.Enabled != sc.PriorEnabled {
		return fmt.Errorf("activation: scutil committed read-back did not confirm the prior proxy state for %s (url=%q present=%v enabled=%v)",
			sc.Service, committed.URL, committed.URLPresent, committed.Enabled)
	}
	if err := session.close(); err != nil {
		return err
	}
	closed = true
	fresh, err := getAutoProxyDarwin(ctx, run, sc.Service)
	if err != nil {
		return err
	}
	if !scopeStateMatchesPrior(fresh, sc) {
		return fmt.Errorf("activation: final read-back did not confirm the prior proxy state for %s (url=%q present=%v enabled=%v)",
			sc.Service, fresh.URL, fresh.URLPresent, fresh.Enabled)
	}
	return nil
}

func resolveNetworkService(session scutilPrefsSession, service, device string) (resolvedNetworkService, error) {
	paths, err := currentNetworkServicePaths(session)
	if err != nil {
		return resolvedNetworkService{}, fmt.Errorf("activation: listing network service preferences: %w", err)
	}
	var deviceMatches, nameMatches []string
	for _, path := range paths {
		nameMatch, deviceMatch, err := networkServicePathMatches(session, path, service, device)
		if err != nil {
			return resolvedNetworkService{}, err
		}
		if nameMatch {
			nameMatches = append(nameMatches, path)
		}
		if deviceMatch {
			deviceMatches = append(deviceMatches, path)
		}
	}
	if device != "" {
		switch len(deviceMatches) {
		case 1:
			return resolvedNetworkService{path: deviceMatches[0], device: device, usedDevice: true}, nil
		case 0:
			// Fall through to the exact UserDefinedName match for services
			// whose raw preferences do not expose a DeviceName.
		default:
			return resolvedNetworkService{}, fmt.Errorf("activation: device %q maps to more than one network service preference", device)
		}
	}
	if len(nameMatches) != 1 {
		return resolvedNetworkService{}, fmt.Errorf("activation: network service %q maps to %d preference entries", service, len(nameMatches))
	}
	return resolvedNetworkService{path: nameMatches[0]}, nil
}

func networkServicePathMatches(session scutilPrefsSession, path, service, device string) (nameMatch, deviceMatch bool, err error) {
	raw, err := session.get(path)
	if err != nil {
		return false, false, fmt.Errorf("activation: reading network service preferences %s: %w", path, err)
	}
	values, err := parseSCUtilScalars(raw)
	if err != nil {
		return false, false, err
	}
	nameMatch = values[serviceNameKey] == service
	if device == "" {
		return nameMatch, false, nil
	}
	children, err := session.list(path)
	if err != nil {
		return false, false, err
	}
	interfacePath := path + "/" + interfacePathName
	if !slicesContains(children, interfacePath) {
		return nameMatch, false, nil
	}
	raw, err = session.get(interfacePath)
	if err != nil {
		return false, false, fmt.Errorf("activation: reading network interface preferences %s: %w", interfacePath, err)
	}
	values, err = parseSCUtilScalars(raw)
	if err != nil {
		return false, false, err
	}
	return nameMatch, values[deviceNameKey] == device, nil
}

func currentNetworkServicePaths(session scutilPrefsSession) ([]string, error) {
	raw, err := session.get("/")
	if err != nil {
		return nil, fmt.Errorf("activation: reading the current network set: %w", err)
	}
	values, err := parseSCUtilScalars(raw)
	if err != nil {
		return nil, err
	}
	currentSet := values["CurrentSet"]
	listPath := currentSet + "/Network/Service"
	if !currentSetServicesRE.MatchString(listPath) {
		return nil, fmt.Errorf("activation: scutil returned invalid CurrentSet %q", currentSet)
	}
	setPaths, err := session.list(listPath)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(setPaths))
	for _, setPath := range setPaths {
		prefix := listPath + "/"
		if !strings.HasPrefix(setPath, prefix) {
			return nil, fmt.Errorf("activation: scutil listed unexpected current-set service path %q", setPath)
		}
		id := strings.TrimPrefix(setPath, prefix)
		if !serviceIDRE.MatchString(id) {
			return nil, fmt.Errorf("activation: scutil listed invalid current-set service id %q", id)
		}
		paths = append(paths, networkServicesPath+"/"+id)
	}
	return paths, nil
}

func slicesContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func networkServiceDeviceDarwin(ctx context.Context, run Runner, service string) (string, error) {
	out, err := run(ctx, "networksetup", "-listnetworkserviceorder")
	if err != nil {
		return "", fmt.Errorf("activation: listing network service order: %w", err)
	}
	device, found, err := parseNetworkServiceDevice(service, out)
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	return device, nil
}

func parseNetworkServiceDevice(service string, raw []byte) (device string, found bool, err error) {
	lines := splitLines(raw)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		closeIndex := strings.Index(trimmed, ") ")
		if !strings.HasPrefix(trimmed, "(") || closeIndex < 2 || trimmed[closeIndex+2:] != service {
			continue
		}
		if found {
			return "", false, fmt.Errorf("activation: network service order lists %q more than once", service)
		}
		found = true
		for j := i + 1; j < len(lines); j++ {
			detail := strings.TrimSpace(lines[j])
			if detail == "" {
				continue
			}
			const deviceMarker = ", Device: "
			marker := strings.LastIndex(detail, deviceMarker)
			if !strings.HasPrefix(detail, "(Hardware Port: ") || marker < 0 || !strings.HasSuffix(detail, ")") {
				break
			}
			device = strings.TrimSuffix(detail[marker+len(deviceMarker):], ")")
			if err := validateArgvSafe(device); err != nil {
				return "", false, err
			}
			break
		}
	}
	return device, found, nil
}

func scopeStateMatchesPrior(state ScopeState, prior ProxyScope) bool {
	if state.URLPresent != prior.PriorURLPresent || state.Enabled != prior.PriorEnabled {
		return false
	}
	return !prior.PriorURLPresent || state.URL == prior.PriorURL
}
