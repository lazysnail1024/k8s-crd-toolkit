package tla_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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
		"stratum1_concurrency/ToolkitCoordinatorE2E.tla",
		"stratum2_text/SourceCoordinates.tla",
		"stratum2_text/EditPlan.tla",
		"stratum3_yaml/YAMLViewSemantics.tla",
		"stratum3_yaml/YAMLValueSemantics.tla",
		"stratum4_schema/SchemaCompileSemantics.tla",
		"stratum4_schema/SchemaValidateSemantics.tla",
		"stratum4_schema/SchemaQuerySemantics.tla",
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
		})
	}
}

func TestTLCModelSuite(t *testing.T) {
	tc := requireToolchain(t)

	type modelCase struct {
		name              string
		spec              string
		cfg               string
		expectPass        bool
		expectViolatedInv string
	}
	cases := []modelCase{
		// Stratum I: Concurrency & Lifecycle
		{name: "IndexLifecycle", spec: "stratum1_concurrency/IndexLifecycle.tla", cfg: "stratum1_concurrency/IndexLifecycle.cfg", expectPass: true},
		{name: "IndexSymbolQueryContext", spec: "stratum1_concurrency/IndexSymbolQueryContext.tla", cfg: "stratum1_concurrency/IndexSymbolQueryContext.cfg", expectPass: true},
		{name: "WorkspaceDocuments", spec: "stratum1_concurrency/WorkspaceDocuments.tla", cfg: "stratum1_concurrency/WorkspaceDocuments.cfg", expectPass: true},
		{name: "WorkspaceQueues", spec: "stratum1_concurrency/WorkspaceQueues.tla", cfg: "stratum1_concurrency/WorkspaceQueues.cfg", expectPass: true},
		{name: "WorkspaceQueues_Fairness", spec: "stratum1_concurrency/WorkspaceQueues.tla", cfg: "stratum1_concurrency/WorkspaceQueues_Fairness.cfg", expectPass: true},
		{name: "WorkspaceMembership", spec: "stratum1_concurrency/WorkspaceMembership.tla", cfg: "stratum1_concurrency/WorkspaceMembership.cfg", expectPass: true},
		{name: "WorkspaceScanner", spec: "stratum1_concurrency/WorkspaceScanner.tla", cfg: "stratum1_concurrency/WorkspaceScanner.cfg", expectPass: true},
		{name: "WorkspaceScanner_BugWitness_T15", spec: "stratum1_concurrency/WorkspaceScanner.tla", cfg: "stratum1_concurrency/WorkspaceScanner_BugWitness.cfg", expectPass: false, expectViolatedInv: "IntrusiveListIntegrityInv"},
		{name: "ParserWorkerPool", spec: "stratum1_concurrency/ParserWorkerPool.tla", cfg: "stratum1_concurrency/ParserWorkerPool.cfg", expectPass: true},
		{name: "ParserWorkerPool_BugWitness_T07", spec: "stratum1_concurrency/ParserWorkerPool.tla", cfg: "stratum1_concurrency/ParserWorkerPool_BugWitness.cfg", expectPass: false, expectViolatedInv: "CanceledAdmissionCanAbortInv"},
		{name: "ToolkitCoordinatorE2E", spec: "stratum1_concurrency/ToolkitCoordinatorE2E.tla", cfg: "stratum1_concurrency/ToolkitCoordinatorE2E.cfg", expectPass: true},

		// Stratum II: Text Coordinates & Atomic Edit Plans
		{name: "SourceCoordinates", spec: "stratum2_text/SourceCoordinates.tla", cfg: "stratum2_text/SourceCoordinates.cfg", expectPass: true},
		{name: "EditPlan", spec: "stratum2_text/EditPlan.tla", cfg: "stratum2_text/EditPlan.cfg", expectPass: true},

		// Stratum III: YAML View & Value Projection
		{name: "YAMLViewSemantics", spec: "stratum3_yaml/YAMLViewSemantics.tla", cfg: "stratum3_yaml/YAMLViewSemantics.cfg", expectPass: true},
		{name: "YAMLViewSemantics_BugWitness", spec: "stratum3_yaml/YAMLViewSemantics.tla", cfg: "stratum3_yaml/YAMLViewSemantics_BugWitness.cfg", expectPass: false, expectViolatedInv: "FastParseMatchesFallbackInv"},
		{name: "YAMLValueSemantics", spec: "stratum3_yaml/YAMLValueSemantics.tla", cfg: "stratum3_yaml/YAMLValueSemantics.cfg", expectPass: true},
		{name: "YAMLValueSemantics_BugWitness", spec: "stratum3_yaml/YAMLValueSemantics.tla", cfg: "stratum3_yaml/YAMLValueSemantics_BugWitness.cfg", expectPass: false, expectViolatedInv: "ProjectionParityInv"},

		// Stratum IV: JSON Schema Compiler, Validator & Query Engine
		{name: "SchemaCompileSemantics", spec: "stratum4_schema/SchemaCompileSemantics.tla", cfg: "stratum4_schema/SchemaCompileSemantics.cfg", expectPass: true},
		{name: "SchemaCompileSemantics_BugWitness", spec: "stratum4_schema/SchemaCompileSemantics.tla", cfg: "stratum4_schema/SchemaCompileSemantics_BugWitness.cfg", expectPass: false, expectViolatedInv: "CacheValidationEqInv"},
		{name: "SchemaValidateSemantics", spec: "stratum4_schema/SchemaValidateSemantics.tla", cfg: "stratum4_schema/SchemaValidateSemantics.cfg", expectPass: true},
		{name: "SchemaValidateSemantics_BugWitness", spec: "stratum4_schema/SchemaValidateSemantics.tla", cfg: "stratum4_schema/SchemaValidateSemantics_BugWitness.cfg", expectPass: false, expectViolatedInv: "ValidMemoMatchesRefInv"},
		{name: "SchemaQuerySemantics", spec: "stratum4_schema/SchemaQuerySemantics.tla", cfg: "stratum4_schema/SchemaQuerySemantics.cfg", expectPass: true},
		{name: "SchemaQuerySemantics_BugWitness", spec: "stratum4_schema/SchemaQuerySemantics.tla", cfg: "stratum4_schema/SchemaQuerySemantics_BugWitness.cfg", expectPass: false, expectViolatedInv: "StatelessMatchesRefInv"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	workers := strconv.Itoa(max(1, min(runtime.NumCPU(), 8)))
	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			res, err := tc.RunTLC(ctx, filepath.Clean(tcCase.spec), filepath.Clean(tcCase.cfg), tla.TLCOptions{
				Workers: workers,
				MaxHeap: "2g",
			})
			if err != nil {
				t.Fatalf("RunTLC harness error: %v", err)
			}
			t.Logf("%s: passed=%v states=%d distinct=%d violated=%q duration=%s",
				tcCase.name, res.Passed, res.StatesGenerated, res.DistinctStates, res.ViolatedInvariant, res.Duration.Round(time.Millisecond))
			if tcCase.expectPass && !res.Passed {
				t.Fatalf("expected PASS for %s, got exit=%d inv=%q prop=%q\n%s",
					tcCase.name, res.ExitCode, res.ViolatedInvariant, res.ViolatedProperty, res.Output)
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
