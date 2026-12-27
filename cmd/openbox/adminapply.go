package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// `openbox admin-apply --plan <path> --plan-sha256 <hash> --purpose <purpose>
// --json` is the privileged half of a
// system-proxy or CA-trust change the app could not ask sudo for, and of
// every install or removal of OpenBox's administrator-owned hooks
// (applyHooksPlan, which re-derives every entry from code). The app
// runs it as root through the macOS administrator dialog, on the signed copy
// inside its bundle after verifying the signature. It runs only the
// allow-listed writes the plan names and the record backs, re-derives the CA
// itself, and writes nothing under any home directory: the record is
// updated afterwards by `openbox admin-finalize`, as the developer.

// adminNow is the clock admin-apply checks plan freshness against, and
// loadRootAdminPlan how root reads a plan (the owner's home from the user
// database); both are seams for tests that cannot be root.
var (
	adminNow          = time.Now
	loadRootAdminPlan = activation.LoadAdminPlan
)

func (a *app) euid() int {
	if a.geteuid != nil {
		return a.geteuid()
	}
	return os.Geteuid()
}

func (a *app) runAdminApply(args []string) int {
	// This repair precedes secure-desktop consent. Its elevated operation is
	// fixed by the binary and takes no plan or paths from the user's account.
	if runtime.GOOS == "windows" && len(args) == 1 && args[0] == "--"+uninstallApprovalRepair {
		return a.applyUninstallApprovalRepair()
	}
	fs := a.newFlagSet("openbox admin-apply")
	bundle := fs.String("desktop-bundle", "", "source of the approved Desktop engine")
	recoverEngine := fs.Bool("desktop-recover", false, "apply the confirmed Desktop protection recovery")
	devPin := fs.String("desktop-dev-pin", "", "identity of the staged Desktop development engine")
	planPath := fs.String("plan", "", "the admin plan that openbox init or openbox uninstall wrote (required)")
	planSHA256 := fs.String("plan-sha256", "", "the SHA-256 of the plan that was approved (required)")
	purpose := fs.String("purpose", "", "what the approved plan is for (required)")
	minimum := fs.String("minimum-version", "", "refuse to run as a build older than this")
	fs.Usage = func() {
		fmt.Fprintln(a.stderr, "usage: openbox admin-apply --plan <path> --plan-sha256 <hash> --purpose <purpose> --json")
		fmt.Fprintln(a.stderr, "Applies the system proxy, CA trust or managed hooks change a plan names. Runs as an administrator; the install or the OpenBox app runs it.")
		fs.PrintDefaults()
	}
	if _, ok := parseFlags(fs, args); !ok {
		return exitUsage
	}
	if fs.NArg() > 0 || *planPath == "" {
		fs.Usage()
		return exitUsage
	}
	// Before the plan is read: on Windows this also verifies the binary's own
	// signature and location, so a copy started elevated some other way stops.
	if err := a.adminApplyPrivileged(); err != nil {
		return a.machineError("not_root", exitUsage, err.Error())
	}
	if err := checkMinimumVersion(currentVersionInfo(), *minimum); err != nil {
		return a.machineError("old_cli", exitError, err.Error())
	}
	ap, err := loadRootAdminPlan(*planPath)
	if err != nil {
		return a.machineError("bad_plan", exitError, err.Error())
	}
	// The file could be rewritten while the system asked for a password: only
	// the plan that was approved is applied, never one found in its place.
	if err := ap.CheckRef(activation.AdminPlanRef{Path: *planPath, SHA256: *planSHA256, Purpose: *purpose}); err != nil {
		return a.machineError("bad_plan", exitError, err.Error())
	}
	if *recoverEngine != (ap.Purpose == activation.AdminPurposeRecoverEngine) {
		return a.machineError("bad_plan", exitError, "the native administrator request did not authorize this protection action")
	}
	if *recoverEngine && *bundle == "" {
		return a.machineError("bad_plan", exitError, "protection recovery requires a verified Desktop package")
	}
	if !*recoverEngine && (*devPin != "" || *bundle != "") && ap.Purpose != activation.AdminPurposeUpdateEngine {
		return a.machineError("bad_plan", exitError, "the development identity is only accepted for a protection update")
	}
	if ap.HooksPlan() {
		if err := ap.CheckFresh(adminNow()); err != nil {
			return a.machineError("bad_plan", exitError, err.Error())
		}
		report := func(r activation.AdminOpResult) {
			a.step(r.Op.Kind, r.Status, r.Detail, adminOpFields(r.Op))
		}
		var err error
		if *recoverEngine {
			err = applyDesktopApprovalRecovery(ap, *bundle, *devPin, report)
		} else if ap.Purpose == activation.AdminPurposeUpdateEngine {
			err = applyDesktopEngineUpdate(ap, *devPin, *bundle, report)
		} else {
			err = applyHooksPlan(ap, report)
		}
		if err != nil {
			return a.machineError("apply_failed", exitError, err.Error())
		}
		a.setResult("plan", ap.Path)
		return exitOK
	}
	entry, err := activation.LoadSystemEntryOwned(ap.Home, ap.UID)
	if err != nil {
		return a.machineError("bad_record", exitError, err.Error())
	}
	if a.managedRelay {
		if err := applyProtectedRelay(ap, entry, func(r activation.AdminOpResult) { a.step(r.Op.Kind, r.Status, r.Detail, adminOpFields(r.Op)) }); err != nil {
			return a.machineError("apply_failed", exitError, err.Error())
		}
		a.setResult("plan", ap.Path)
		return exitOK
	}
	ca, cleanup, err := rootCopyOfCA(ap)
	if err != nil {
		return a.machineError("bad_ca", exitError, err.Error())
	}
	defer cleanup()

	err = activation.ApplyAdminPlan(context.Background(), systemPACRunner, ap, entry, ca, adminNow(), func(r activation.AdminOpResult) {
		a.step(r.Op.Kind, r.Status, r.Detail, adminOpFields(r.Op))
	})
	if err != nil {
		return a.machineError("apply_failed", exitError, err.Error())
	}
	a.setResult("plan", ap.Path)
	return exitOK
}

// checkMinimumVersion refuses to act as root in a build older than the one the
// desktop app carries. An older release is genuinely signed, so the signature
// check alone would let it back in with whatever a later one fixed.
func checkMinimumVersion(own versionInfo, minimum string) error {
	if minimum == "" {
		return nil
	}
	floor, ok := engineVersionOf(minimum, own.BuildChannel)
	if !ok || floor.sem == nil {
		return fmt.Errorf("the minimum version %q is not a version", minimum)
	}
	self, ok := engineVersionOf(own.Version, own.BuildChannel)
	if !ok || self.olderThan(floor) {
		return fmt.Errorf("this OpenBox CLI, version %s, is older than the app that started it (%s); reinstall Catalyst", own.Version, minimum)
	}
	return nil
}

// rootCopyOfCA re-derives the transport CA from the plan owner's home,
// ignoring anything the plan says about it: the certificate must be a file
// the owner owns, parse, and carry OpenBox's CA common name. Its bytes are
// copied into a root-owned temporary directory, and that copy is what root
// trusts. A missing CA is the zero AdminCA.
func rootCopyOfCA(ap activation.AdminPlan) (activation.AdminCA, func(), error) {
	noop := func() {}
	certPath, _ := transport.CAPaths(filepath.Join(ap.Home, ".openbox"))
	raw, err := activation.ReadOwnedFile(certPath, ap.UID)
	if errors.Is(err, os.ErrNotExist) {
		return activation.AdminCA{}, noop, nil
	}
	if err != nil {
		return activation.AdminCA{}, noop, err
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return activation.AdminCA{}, noop, fmt.Errorf("%s is not a PEM certificate", certPath)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return activation.AdminCA{}, noop, fmt.Errorf("%s: %w", certPath, err)
	}
	if cert.Subject.CommonName != activation.CACommonName {
		return activation.AdminCA{}, noop, fmt.Errorf("%s is not the OpenBox transport CA (subject %q)", certPath, cert.Subject.CommonName)
	}
	sha1, err := activation.SHA1Fingerprint(raw)
	if err != nil {
		return activation.AdminCA{}, noop, err
	}
	dir, err := os.MkdirTemp("", "openbox-admin-")
	if err != nil {
		return activation.AdminCA{}, noop, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	copyPath := filepath.Join(dir, "transport-ca.pem")
	if err := os.WriteFile(copyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		cleanup()
		return activation.AdminCA{}, noop, err
	}
	return activation.AdminCA{PEM: raw, Path: copyPath, SHA1: sha1}, cleanup, nil
}

func adminOpFields(op activation.AdminOp) map[string]any {
	fields := map[string]any{}
	for k, v := range op.Args {
		fields[k] = v
	}
	return fields
}

// machineError ends a run with a coded error; at a terminal it is an ordinary
// error line.
func (a *app) machineError(code string, exit int, message string) int {
	fmt.Fprintf(a.stderr, "error: %s\n", message)
	if a.machine && a.machineFail == nil {
		a.machineFail = &machineInputError{code: code, exit: exit, message: message}
	}
	return exit
}
