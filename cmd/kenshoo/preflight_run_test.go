package main

import (
	"context"
	"strings"
	"testing"

	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
)

func TestRunEnvironmentProblemIsExit1WithItsReasonInTheLog(t *testing.T) {
	h := newHarness(t)
	h.fr.restoreErr = &restorer.PreflightError{
		Reason: restorer.ReasonExtensionUnavailable,
		Detail: `the backup needs extension "postgis", which the throwaway server does not have: use a server image that includes it`,
	}
	code, out, errOut := h.run(context.Background(), t)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1: kenshoo could not judge this backup (stderr: %s)", code, errOut)
	}
	contains(t, "stderr", errOut, "cannot restore this backup here (extension_unavailable)", `extension "postgis"`)
	if strings.Contains(errOut, "hint: set") {
		t.Errorf("stderr = %q: the debug-output hint does not apply to a preflight problem", errOut)
	}
	if strings.Contains(out, "verdict") {
		t.Errorf("checks ran after a preflight problem: %q", out)
	}
	if h.db.drops != 1 {
		t.Errorf("drops = %d, want 1", h.db.drops)
	}
	gone(t, h.fr.artPath)
}

func TestRunUnreadableArchiveIsExit5WithItsReasonInTheLog(t *testing.T) {
	h := newHarness(t)
	h.fr.restoreErr = &restorer.PreflightError{
		Reason:    restorer.ReasonUnreadableArchive,
		Detail:    "pg_restore --list could not read the archive (exit status 1)",
		BadBackup: true,
	}
	code, _, errOut := h.run(context.Background(), t)
	if code != 5 {
		t.Fatalf("exit code = %d, want 5: an unreadable archive is a bad backup (stderr: %s)", code, errOut)
	}
	contains(t, "stderr", errOut, "backup could not be restored (unreadable_archive)")
	if strings.Contains(errOut, "hint: set") {
		t.Errorf("stderr = %q: the debug-output hint does not apply to a preflight problem", errOut)
	}
}

func TestRunGivesTheRestorerTheServerMajorAndTheExtensionProber(t *testing.T) {
	h := newHarness(t)
	if code, _, errOut := h.run(context.Background(), t); code != 0 {
		t.Fatalf("exit code = %d (stderr: %s)", code, errOut)
	}
	if h.fr.target.ServerMajor != 16 {
		t.Errorf("Target.ServerMajor = %d, want 16", h.fr.target.ServerMajor)
	}
	if h.fr.target.Extensions == nil {
		t.Error("Target.Extensions is nil: the extension check would never run")
	}
}
