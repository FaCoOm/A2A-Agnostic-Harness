package harnesskit

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
)

func TestResolveProfilesAndModes(t *testing.T) {
	t.Parallel()

	pDefault, err := ResolveProfile("", false)
	if err != nil || pDefault.ID != "agy" || pDefault.Args[2] != "--include-default-customizations=false" {
		t.Fatalf("unexpected default profile: %+v err=%v", pDefault, err)
	}
	if pDefault.ModeForPolicy("read-only-review") != "default" || pDefault.ModeForPolicy("workspace-patch") != "accept-edits" {
		t.Fatalf("unexpected agy mode mappings: %+v", pDefault.ModeByPolicy)
	}

	pOptIn, err := ResolveProfile("agy", true)
	if err != nil || pOptIn.Args[2] != "--include-default-customizations=true" {
		t.Fatalf("unexpected opt-in agy profile: %+v err=%v", pOptIn, err)
	}

	pOC, err := ResolveProfile("opencode", false)
	if err != nil || pOC.ID != "opencode" || pOC.DefaultModel != "omniroute/auto" {
		t.Fatalf("unexpected opencode profile: %+v err=%v", pOC, err)
	}
	if pOC.ModeForPolicy("read-only-review") != "plan" || pOC.ModeForPolicy("workspace-patch") != "build" {
		t.Fatalf("unexpected opencode mode mappings: %+v", pOC.ModeByPolicy)
	}

	var emptyProfile WorkerProfile
	if emptyProfile.ModeForPolicy("read-only-review") != "" {
		t.Fatalf("expected empty mode for uninitialized profile")
	}

	if _, err := ResolveProfile("unknown-worker", false); err == nil {
		t.Fatalf("expected error for unknown worker profile")
	}
}

func TestResolveOSCommandAndRequestBuilders(t *testing.T) {
	t.Parallel()

	args := []string{"acp", "--pure"}
	bin, resolvedArgs := ResolveOSCommand("git", args)
	if bin == "" || len(resolvedArgs) != 2 {
		t.Fatalf("unexpected ResolveOSCommand output: bin=%q args=%v", bin, resolvedArgs)
	}

	if runtime.GOOS == "windows" {
		tmpCmd := filepath.Join(t.TempDir(), "tool.cmd")
		if err := os.WriteFile(tmpCmd, []byte("@echo off\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wBin, wArgs := ResolveOSCommand(tmpCmd, args)
		if wBin != "cmd.exe" || len(wArgs) != 4 || wArgs[0] != "/c" || !strings.HasSuffix(wArgs[1], "tool.cmd") {
			t.Fatalf("expected cmd.exe /c wrapper for .cmd, got bin=%q args=%v", wBin, wArgs)
		}
	}

	rev := NewReviewRequest("r1", "ws1", "Review code")
	if err := contracts.ValidateRequest(rev); err != nil || rev.Operation != contracts.OpReview {
		t.Fatalf("invalid review request from builder: %+v err=%v", rev, err)
	}

	pat := NewPatchRequest("r2", "ws1", "0fc17dc", "Fix bug")
	if err := contracts.ValidateRequest(pat); err != nil || pat.Operation != contracts.OpImplement {
		t.Fatalf("invalid patch request from builder: %+v err=%v", pat, err)
	}

	// Verify NewACPClientForProfile spawns a process cleanly and closes without leak
	proc, err := NewACPClientForProfile(context.Background(), WorkerProfile{Binary: "git", Args: []string{"--version"}}, "")
	if err != nil {
		t.Fatalf("NewACPClientForProfile failed: %v", err)
	}
	_ = proc.Close()
}
