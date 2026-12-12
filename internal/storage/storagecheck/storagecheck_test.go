// ASSUMPTIONS:
//   - The per-rule analysistest fixtures live under testdata/src/ as the GOPATH packages
//     importrule, rawpool, rawexec, querytext and safetext (one package per rule; "import"
//     is a Go keyword, so that rule's package is named importrule).
//   - Every diagnostic message contains the bare name of its rule: import, rawpool, rawexec,
//     querytext or safetext.
//   - The testdata/src tree is loadable in GOPATH mode (GO111MODULE=off), the same way
//     analysistest itself loads it.
//   - The fixture example.com/m/internal/storage/shortcut triggers each of the five rules at
//     least once, since it "does every forbidden thing".
//   - checker.Analyze accepts a zero-valued *checker.Options.
package storagecheck_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagecheck"
)

const (
	storagecheckModule        = "github.com/OpenPhase-Labs-Org/tsigma"
	storagecheckFacadeSuffix  = "- use the storage facade"
	storagecheckFixtureFacade = "example.com/m/internal/storage/postgres"
	storagecheckFixtureBypass = "example.com/m/internal/storage/shortcut"
)

var storagecheckRuleNames = []string{"import", "rawpool", "rawexec", "querytext", "safetext"}

type storagecheckReport struct {
	pos     string
	message string
}

func storagecheckTestdataDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	return filepath.Join(wd, "testdata")
}

func storagecheckModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	for {
		_, statErr := os.Stat(filepath.Join(dir, "go.mod"))
		if statErr == nil {
			return dir
		}
		if !os.IsNotExist(statErr) {
			t.Fatalf("stat go.mod in %s: %v", dir, statErr)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod found above the test directory")
		}
		dir = parent
	}
}

func storagecheckRequireNoLoadErrors(t *testing.T, pkgs []*packages.Package) {
	t.Helper()
	for _, p := range pkgs {
		for _, e := range p.Errors {
			t.Errorf("load error in %s: %v", p.ID, e)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// storagecheckLoadFixture loads one testdata/src package in GOPATH mode, as analysistest does.
func storagecheckLoadFixture(t *testing.T, pkgPath string) []*packages.Package {
	t.Helper()
	dir := storagecheckTestdataDir(t)
	cfg := &packages.Config{
		Context: t.Context(),
		Mode:    packages.LoadAllSyntax,
		Dir:     dir,
		Env: append(os.Environ(),
			"GOPATH="+dir,
			"GO111MODULE=off",
			"GOPROXY=off",
			"GOFLAGS=",
			"GOWORK=off",
		),
	}
	pkgs, err := packages.Load(cfg, pkgPath)
	if err != nil {
		t.Fatalf("packages.Load(%q): %v", pkgPath, err)
	}
	if len(pkgs) == 0 {
		t.Fatalf("packages.Load(%q) returned no packages", pkgPath)
	}
	storagecheckRequireNoLoadErrors(t, pkgs)
	return pkgs
}

// storagecheckRun runs the Analyzer over pkgs and returns every report on a root package.
func storagecheckRun(t *testing.T, pkgs []*packages.Package) []storagecheckReport {
	t.Helper()
	graph, err := checker.Analyze([]*analysis.Analyzer{storagecheck.Analyzer}, pkgs, &checker.Options{})
	if err != nil {
		t.Fatalf("checker.Analyze: %v", err)
	}
	var reports []storagecheckReport
	for act := range graph.All() {
		if act.Analyzer != storagecheck.Analyzer {
			continue
		}
		if act.Err != nil {
			t.Fatalf("storagecheck failed on %s: %v", act.Package.ID, act.Err)
		}
		if !act.IsRoot {
			continue
		}
		for _, d := range act.Diagnostics {
			reports = append(reports, storagecheckReport{
				pos:     act.Package.Fset.Position(d.Pos).String(),
				message: d.Message,
			})
		}
	}
	return reports
}

func TestAnalyzerIsNamedStoragecheck(t *testing.T) {
	if storagecheck.Analyzer == nil {
		t.Fatal("storagecheck.Analyzer is nil")
	}
	if got := storagecheck.Analyzer.Name; got != "storagecheck" {
		t.Errorf("Analyzer.Name = %q, want %q", got, "storagecheck")
	}
	if storagecheck.Analyzer.Doc == "" {
		t.Error("Analyzer.Doc is empty")
	}
	if storagecheck.Analyzer.Run == nil {
		t.Error("Analyzer.Run is nil")
	}
}

func TestEachRuleReportsEveryViolationAndNoCleanCode(t *testing.T) {
	dir := storagecheckTestdataDir(t)
	tests := []struct {
		rule string
		pkg  string
	}{
		{rule: "import", pkg: "importrule"},
		{rule: "rawpool", pkg: "rawpool"},
		{rule: "rawexec", pkg: "rawexec"},
		{rule: "querytext", pkg: "querytext"},
		{rule: "safetext", pkg: "safetext"},
	}
	for _, tc := range tests {
		t.Run(tc.rule, func(t *testing.T) {
			results := analysistest.Run(t, dir, storagecheck.Analyzer, tc.pkg)
			if len(results) == 0 {
				t.Fatalf("analysistest.Run(%q) returned no results", tc.pkg)
			}
		})
	}
}

func TestRuleFixtureReportsNameTheirRuleAndPointAtTheFacade(t *testing.T) {
	tests := []struct {
		rule string
		pkg  string
	}{
		{rule: "import", pkg: "importrule"},
		{rule: "rawpool", pkg: "rawpool"},
		{rule: "rawexec", pkg: "rawexec"},
		{rule: "querytext", pkg: "querytext"},
		{rule: "safetext", pkg: "safetext"},
	}
	for _, tc := range tests {
		t.Run(tc.rule, func(t *testing.T) {
			reports := storagecheckRun(t, storagecheckLoadFixture(t, tc.pkg))
			if len(reports) == 0 {
				t.Fatalf("fixture %s produced no reports; it must contain violations of %s", tc.pkg, tc.rule)
			}
			sawRule := false
			for _, r := range reports {
				if !strings.HasSuffix(r.message, storagecheckFacadeSuffix) {
					t.Errorf("%s: report %q does not end with %q", r.pos, r.message, storagecheckFacadeSuffix)
				}
				if strings.Contains(r.message, tc.rule) {
					sawRule = true
				}
			}
			if !sawRule {
				t.Errorf("no report in fixture %s names rule %q; got %v", tc.pkg, tc.rule, reports)
			}
		})
	}
}

func TestFacadePackageIsExemptFromEveryRule(t *testing.T) {
	dir := storagecheckTestdataDir(t)
	analysistest.Run(t, dir, storagecheck.Analyzer, storagecheckFixtureFacade)

	reports := storagecheckRun(t, storagecheckLoadFixture(t, storagecheckFixtureFacade))
	if len(reports) != 0 {
		t.Errorf("facade package %s must never be reported; got %d reports: %v",
			storagecheckFixtureFacade, len(reports), reports)
	}
}

func TestNewPackageUnderStorageIsChecked(t *testing.T) {
	dir := storagecheckTestdataDir(t)
	analysistest.Run(t, dir, storagecheck.Analyzer, storagecheckFixtureBypass)

	reports := storagecheckRun(t, storagecheckLoadFixture(t, storagecheckFixtureBypass))
	if len(reports) == 0 {
		t.Fatalf("package %s is not exempt and does every forbidden thing; got no reports", storagecheckFixtureBypass)
	}
	seen := make(map[string]bool, len(storagecheckRuleNames))
	for _, r := range reports {
		if !strings.HasSuffix(r.message, storagecheckFacadeSuffix) {
			t.Errorf("%s: report %q does not end with %q", r.pos, r.message, storagecheckFacadeSuffix)
		}
		named := false
		for _, rule := range storagecheckRuleNames {
			if strings.Contains(r.message, rule) {
				seen[rule] = true
				named = true
			}
		}
		if !named {
			t.Errorf("%s: report %q names none of the rules %v", r.pos, r.message, storagecheckRuleNames)
		}
	}
	for _, rule := range storagecheckRuleNames {
		if !seen[rule] {
			t.Errorf("rule %q never reported in %s", rule, storagecheckFixtureBypass)
		}
	}
}

func TestModuleHasNoFacadeBypass(t *testing.T) {
	root := storagecheckModuleRoot(t)
	cfg := &packages.Config{
		Context: t.Context(),
		Mode:    packages.LoadAllSyntax,
		Dir:     root,
		Tests:   true,
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		t.Fatalf("packages.Load(./...): %v", err)
	}
	storagecheckRequireNoLoadErrors(t, pkgs)

	paths := make(map[string]bool)
	for _, p := range pkgs {
		paths[p.PkgPath] = true
	}
	if len(paths) < 15 {
		t.Errorf("loaded %d distinct packages, want at least 15", len(paths))
	}
	for _, want := range []string{
		storagecheckModule + "/internal/core/app",
		storagecheckModule + "/internal/storage/postgres",
		storagecheckModule + "/internal/storage/mysql",
	} {
		if !paths[want] {
			t.Errorf("package %s was not loaded", want)
		}
	}

	reports := storagecheckRun(t, pkgs)
	for _, r := range reports {
		t.Errorf("%s: %s", r.pos, r.message)
	}
	if len(reports) != 0 {
		t.Errorf("module has %d facade-bypass reports, want 0", len(reports))
	}
}
