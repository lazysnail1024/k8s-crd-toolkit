package tla_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	tla "github.com/lazysnail1024/k8s-crd-toolkit/formal/tla"
)

func requireToolchain(t *testing.T) tla.Toolchain {
	t.Helper()
	tc, err := tla.DiscoverToolchain(".")
	if err != nil {
		if os.Getenv("TOOLKIT_REQUIRE_TLA") == "1" {
			t.Fatalf("TLA+ toolchain required (TOOLKIT_REQUIRE_TLA=1): %v", err)
		}
		t.Skipf("skipping TLC test (toolchain unavailable in current environment; set TOOLKIT_REQUIRE_TLA=1 to enforce): %v", err)
	}
	return tc
}

func TestSANYAllModules(t *testing.T) {
	tc := requireToolchain(t)
	specs := []string{
		"common/ToolkitCommon.tla",
		"stratum1_concurrency/IndexLifecycle.tla",
		"stratum1_concurrency/IndexSymbolQueryContext.tla",
		"stratum1_concurrency/WorkspaceDocuments.tla",
		"stratum1_concurrency/WorkspaceQueues.tla",
		"stratum1_concurrency/WorkspaceMembership.tla",
		"stratum1_concurrency/WorkspaceScanner.tla",
		"stratum1_concurrency/ParserWorkerPool.tla",
		"stratum2_text/EditPlan.tla",
		"stratum4_schema/SchemaValidateSemantics.tla",
		"trace/IndexTraceValidate.tla",
		"trace/DocumentsTraceValidate.tla",
		"trace/WorkQueueTraceValidate.tla",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, rel := range specs {
		t.Run(rel, func(t *testing.T) {
			out, err := tc.RunSANY(ctx, rel)
			if err != nil {
				t.Fatalf("SANY failed on %s: %v\n%s", rel, err, out)
			}
			if strings.Contains(out, "Warning:") || strings.Contains(out, "*** Warnings:") {
				t.Fatalf("SANY emitted unexpected warning on %s:\n%s", rel, out)
			}
		})
	}
}

func TestTLCModelSuite(t *testing.T) {
	tc := requireToolchain(t)

	type modelCase struct {
		name               string
		spec               string
		cfg                string
		checkDeadlock      bool
		deadlockSkipReason string
		expectPass         bool
		expectViolatedInv  string
	}
	cases := []modelCase{
		// Stratum I: Concurrency & Lifecycle
		{
			name:          "IndexLifecycle",
			spec:          "stratum1_concurrency/IndexLifecycle.tla",
			cfg:           "stratum1_concurrency/IndexLifecycle.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},
		{
			name:               "IndexSymbolQueryContext",
			spec:               "stratum1_concurrency/IndexSymbolQueryContext.tla",
			cfg:                "stratum1_concurrency/IndexSymbolQueryContext.cfg",
			checkDeadlock:      false,
			deadlockSkipReason: "finite-step single-query model terminates at qPC=done and generation=MaxGen without terminal self-loop",
			expectPass:         true,
		},
		{
			name:          "WorkspaceDocuments",
			spec:          "stratum1_concurrency/WorkspaceDocuments.tla",
			cfg:           "stratum1_concurrency/WorkspaceDocuments.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},
		{
			name:          "WorkspaceQueues",
			spec:          "stratum1_concurrency/WorkspaceQueues.tla",
			cfg:           "stratum1_concurrency/WorkspaceQueues.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},
		{
			name:          "WorkspaceQueues_Fairness",
			spec:          "stratum1_concurrency/WorkspaceQueues.tla",
			cfg:           "stratum1_concurrency/WorkspaceQueues_Fairness.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},
		{
			name:          "WorkspaceMembership",
			spec:          "stratum1_concurrency/WorkspaceMembership.tla",
			cfg:           "stratum1_concurrency/WorkspaceMembership.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},
		{
			name:          "WorkspaceScanner",
			spec:          "stratum1_concurrency/WorkspaceScanner.tla",
			cfg:           "stratum1_concurrency/WorkspaceScanner.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},
		{
			name:              "WorkspaceScanner_BugWitness_T15",
			spec:              "stratum1_concurrency/WorkspaceScanner.tla",
			cfg:               "stratum1_concurrency/WorkspaceScanner_BugWitness.cfg",
			checkDeadlock:     true,
			expectPass:        false,
			expectViolatedInv: "IntrusiveListIntegrityInv",
		},
		{
			name:          "ParserWorkerPool",
			spec:          "stratum1_concurrency/ParserWorkerPool.tla",
			cfg:           "stratum1_concurrency/ParserWorkerPool.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},
		{
			name:              "ParserWorkerPool_BugWitness_T07",
			spec:              "stratum1_concurrency/ParserWorkerPool.tla",
			cfg:               "stratum1_concurrency/ParserWorkerPool_BugWitness.cfg",
			checkDeadlock:     true,
			expectPass:        false,
			expectViolatedInv: "CanceledAdmissionCanAbortInv",
		},
		{
			name:              "ParserWorkerPool_FastPath_BugWitness",
			spec:              "stratum1_concurrency/ParserWorkerPool.tla",
			cfg:               "stratum1_concurrency/ParserWorkerPool_FastPath_BugWitness.cfg",
			checkDeadlock:     true,
			expectPass:        false,
			expectViolatedInv: "NoBadFastSubmitInv",
		},

		// Stratum II: Atomic Edit Plans
		{
			name:          "EditPlan",
			spec:          "stratum2_text/EditPlan.tla",
			cfg:           "stratum2_text/EditPlan.cfg",
			checkDeadlock: true,
			expectPass:    true,
		},

		// Stratum IV: Memoized Kleene 3-Valued Schema Validation & DraftVersion Gating
		{
			name:               "SchemaValidateSemantics",
			spec:               "stratum4_schema/SchemaValidateSemantics.tla",
			cfg:                "stratum4_schema/SchemaValidateSemantics.cfg",
			checkDeadlock:      false,
			deadlockSkipReason: "finite-step bounded memoized evaluation model terminates at stepCount=2 without terminal self-loop",
			expectPass:         true,
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	workers := strconv.Itoa(max(1, min(runtime.NumCPU(), 8)))
	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			res, err := tc.RunTLC(ctx, filepath.Clean(tcCase.spec), filepath.Clean(tcCase.cfg), tla.TLCOptions{
				CheckDeadlock:      tcCase.checkDeadlock,
				DeadlockSkipReason: tcCase.deadlockSkipReason,
				Workers:            workers,
				MaxHeap:            "2g",
			})
			if err != nil {
				t.Fatalf("RunTLC harness error: %v", err)
			}
			t.Logf("%s: passed=%v checkDeadlock=%v states=%d distinct=%d violated=%q warnings=%d duration=%s",
				tcCase.name, res.Passed, tcCase.checkDeadlock, res.StatesGenerated, res.DistinctStates, res.ViolatedInvariant, len(res.Warnings), res.Duration.Round(time.Millisecond))
			if len(res.Warnings) > 0 {
				t.Fatalf("unexpected TLC warnings for %s (%d): %v\n%s",
					tcCase.name, len(res.Warnings), res.Warnings, res.Output)
			}
			if tcCase.expectPass && !res.Passed {
				t.Fatalf("expected PASS for %s, got exit=%d deadlock=%v inv=%q prop=%q\n%s",
					tcCase.name, res.ExitCode, res.Deadlock, res.ViolatedInvariant, res.ViolatedProperty, res.Output)
			}
			if !tcCase.expectPass {
				if res.Passed {
					t.Fatalf("expected bug-witness failure (%s) for %s, but TLC passed", tcCase.expectViolatedInv, tcCase.name)
				}
				if tcCase.expectViolatedInv != "" && res.ViolatedInvariant != tcCase.expectViolatedInv {
					t.Fatalf("expected violated invariant %q, got %q\n%s", tcCase.expectViolatedInv, res.ViolatedInvariant, res.Output)
				}
			}
		})
	}
}

func TestRunTLCRequiresExplicitDeadlockReason(t *testing.T) {
	var tc tla.Toolchain
	_, err := tc.RunTLC(context.Background(), "stratum2_text/EditPlan.tla", "stratum2_text/EditPlan.cfg", tla.TLCOptions{
		CheckDeadlock: false,
	})
	if err == nil {
		t.Fatal("expected RunTLC to reject CheckDeadlock=false without DeadlockSkipReason")
	}
}

func TestRunTLCFailsOnWarning(t *testing.T) {
	tc := requireToolchain(t)
	tmp := t.TempDir()
	specPath := filepath.Join(tmp, "WarnFixture.tla")
	cfgPath := filepath.Join(tmp, "WarnFixture.cfg")
	specSrc := strings.Join([]string{
		"---- MODULE WarnFixture ----",
		"EXTENDS TLC",
		"CONSTANTS S",
		"VARIABLE x",
		"Sym == Permutations(S)",
		"Init == x \\in S",
		"Next == x' = x",
		"Spec == Init /\\ [][Next]_x",
		"Liveness == <>(x \\in S)",
		"====",
	}, "\n") + "\n"
	cfgSrc := strings.Join([]string{
		"SPECIFICATION Spec",
		"CONSTANTS S = {a, b}",
		"SYMMETRY Sym",
		"PROPERTIES Liveness",
	}, "\n") + "\n"
	if err := os.WriteFile(specPath, []byte(specSrc), 0o644); err != nil {
		t.Fatalf("write fixture spec: %v", err)
	}
	if err := os.WriteFile(cfgPath, []byte(cfgSrc), 0o644); err != nil {
		t.Fatalf("write fixture cfg: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := tc.RunTLC(ctx, specPath, cfgPath, tla.TLCOptions{
		CheckDeadlock: true,
		Workers:       "1",
	})
	if err != nil {
		t.Fatalf("RunTLC harness error: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected WarnFixture TLC process to exit 0 with warnings, got exit=%d:\n%s", res.ExitCode, res.Output)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("expected TLC warning when symmetry is combined with liveness, got none:\n%s", res.Output)
	}
	if res.Passed {
		t.Fatalf("expected RunTLC to mark Passed=false when TLC emits warnings (%v)", res.Warnings)
	}
}
