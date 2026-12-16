package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

var verifyModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$`)

func (a *app) runLMSVerify(args []string) int {
	fs := a.newFlagSet("openbox lms verify")
	provider := fs.String("provider", "", "provider to verify")
	model := fs.String("model", "", "model to verify")
	effort := fs.String("effort", lms.ModelDefault, "selected reasoning effort")
	requireBundled := fs.Bool("require-bundled", false, "require the verified OpenBox Desktop runtime")
	asJSON := fs.Bool("json", false, "print the verification as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !lms.IsCheckerProvider(*provider) || !verifyModelID.MatchString(*model) ||
		!slices.Contains([]string{lms.ModelDefault, "none", "minimal", "low", "medium", "high", "xhigh", "max"}, *effort) {
		return a.errorf("a supported --provider, --model and --effort are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if a.getenv("OPENBOX_LMS_VERIFY_CANCEL_ON_EOF") == "1" && a.stdin != nil {
		// Desktop holds this pipe while its verification UI owns the run.
		// Closing stdin reaches the verifier even on Windows without a console.
		go func() {
			_, _ = io.Copy(io.Discard, a.stdin)
			cancel()
		}()
	}
	selection := lms.Selection{Provider: *provider, Model: *model, Effort: *effort}
	if *requireBundled && devconfig.HasBundledProviderRuntimes() {
		// Checking a model is a user action: it records the install it checks.
		_, _ = devconfig.SelectInstalledProvider(providerruntime.Binary(*provider))
	}
	result := lms.VerifySelection(ctx, selection, *requireBundled)
	if *asJSON {
		return a.printDocument(result)
	}
	if !result.Verified {
		return a.errorf("%s", result.Reason)
	}
	fmt.Fprintf(a.stdout, "Verified a model response from %s using %s.\n", selection.Provider, selection.Model)
	return exitOK
}
