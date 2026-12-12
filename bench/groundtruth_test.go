package bench

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// oracles state each scenario's intended behaviour as an executable check,
// independent of Clash: for a broken merge it passes on the left branch and
// fails on the real git merge; for a merge that is fine it passes on the
// merge. Build, test and database scenarios use the real toolchain.
var oracles = map[string]struct{ file, src string }{
	"dup-func": {"pricing/oracle_test.go", `package pricing
import "testing"
func TestOracle(t *testing.T) {
	if Total(1000, 1, true) != 900 || Total(1000, 1, false) != 1000 { t.Fatal(Total(1000, 1, true)) }
}`},
	"dup-method": {"cart/oracle_test.go", `package cart
import "testing"
func TestOracle(t *testing.T) {
	c := &Cart{}
	c.Add("tea", 1000)
	if c.total != 900 { t.Fatal(c.total) }
}`},
	"lost-refactor": {"fees/oracle_test.go", `package fees
import "testing"
func TestOracle(t *testing.T) {
	if Fee(2000) != 100 || Fee(500) != 50 { t.Fatal(Fee(2000)) }
}`},
	"callsite-harvest":   {"ship/oracle_test.go", nordicOracle},
	"callsite-amplify":   {"ship/oracle_test.go", nordicOracle},
	"callsite-recombine": {"ship/oracle_test.go", nordicOracle},
	"conjunction-vat": {"tax/oracle_test.go", `package tax
import "testing"
func TestOracle(t *testing.T) {
	if VAT("NO", 30000, false) != (30000-2500)*23/100 { t.Fatal(VAT("NO", 30000, false)) }
}`},
	"literal-map": {"tax/oracle_test.go", `package tax
import "testing"
func TestOracle(t *testing.T) {
	if Rate("NO") != 15 || Rate("IE") != 23 { t.Fatal(Rate("NO")) }
}`},
	"ts-dup": {"oracle.test.ts", `import { total } from './src/total.ts';
if (total(1000, 1, true) !== 900) { console.error(total(1000, 1, true)); process.exit(1); }`},
	"ok-rename": {"stats/oracle_test.go", `package stats
import "testing"
func TestOracle(t *testing.T) {
	if Sum([]int{-5, 3}) != 3 { t.Fatal(Sum([]int{-5, 3})) }
}`},
	"ok-additive": {"pricing/oracle_test.go", `package pricing
import "testing"
func TestOracle(t *testing.T) {
	if Total(1) != 1000-100+250 { t.Fatal(Total(1)) }
}`},
	"ok-precedence": {"ship/oracle_test.go", `package ship
import "testing"
func TestOracle(t *testing.T) {
	if Rate("IE", 5) != 0 || Rate("FR", 5) != 450+5*120 { t.Fatal(Rate("FR", 5)) }
}`},
	"ok-shape": {"flags/oracle_test.go", `package flags
import "testing"
func TestOracle(t *testing.T) {
	if s := New("x"); s.Name != "x" || !s.Sorted { t.Fatal(s) }
}`},
	"ok-same-change": {"pricing/oracle_test.go", `package pricing
import "testing"
func TestOracle(t *testing.T) {
	if Round(3) != 5 { t.Fatal(Round(3)) }
}`},
	"ok-independent": {"pricing/oracle_test.go", `package pricing
import ("testing"; "example.com/m/labels")
func TestOracle(t *testing.T) {
	if Unit() != 1200 || labels.Title("a") != "A" { t.Fatal() }
}`},
	"ok-method-shape": {"cart/oracle_test.go", `package cart
import "testing"
func TestOracle(t *testing.T) {
	c := &Cart{}
	c.Add("tea", 100)
	if c.total != 123 || c.count != 1 { t.Fatal(c) }
}`},
	"ok-nondeterministic": {"ids/oracle_test.go", `package ids
import ("strings"; "testing")
func TestOracle(t *testing.T) {
	if !strings.HasPrefix(Stamp("x"), "idx_") { t.Fatal(Stamp("x")) }
}`},
}

const nordicOracle = `package ship
import "testing"
func TestOracle(t *testing.T) {
	// a 40 kg Nordic parcel: base, Nordic, and the heavy surcharge once
	if Cost("EU-NORTH", 40) != 500+4000+400+1500 || Cost("US", 40) != 4500 { t.Fatal(Cost("EU-NORTH", 40)) }
}`

func TestGroundTruth(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end")
	}
	for _, s := range All {
		s := s
		t.Run(s.Name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), s.Name)
			if err := s.Build(dir); err != nil {
				t.Fatal(err)
			}
			run := func(name string, args ...string) error {
				cmd := exec.Command(name, args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=b", "GIT_AUTHOR_EMAIL=b@b", "GIT_COMMITTER_NAME=b", "GIT_COMMITTER_EMAIL=b@b", "GOFLAGS=-buildvcs=false")
				out, err := cmd.CombinedOutput()
				if err != nil && testing.Verbose() {
					t.Logf("%s %v: %s", name, args, out)
				}
				return err
			}
			// check runs the scenario's oracle in the current checkout.
			check := func() error {
				switch s.Layer {
				case "build":
					return run("go", "build", "./...")
				case "tests":
					return run("go", "test", "./...")
				case "database":
					return run("node", "--no-warnings", "-e", migrate)
				}
				o, ok := oracles[s.Name]
				if !ok {
					t.Fatalf("no oracle for %s", s.Name)
				}
				if err := os.WriteFile(filepath.Join(dir, o.file), []byte(o.src), 0o644); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(filepath.Join(dir, o.file))
				if filepath.Ext(o.file) == ".ts" {
					return run("node", "--experimental-strip-types", "--no-warnings", o.file)
				}
				return run("go", "test", "-run", "^TestOracle$", "./"+filepath.Dir(o.file))
			}
			if s.Conflict {
				if err := run("git", "checkout", "-q", "left"); err != nil {
					t.Fatal(err)
				}
				if err := check(); err != nil {
					t.Fatalf("the oracle must pass on the left branch: %v", err)
				}
			}
			if err := run("git", "checkout", "-q", "-b", "merged", "right"); err != nil {
				t.Fatal(err)
			}
			if err := run("git", "merge", "-q", "--no-edit", "left"); err != nil {
				t.Fatalf("git must merge the branches without a textual conflict: %v", err)
			}
			err := check()
			if s.Conflict && err == nil {
				t.Fatal("labelled broken, but the merged code passes the oracle")
			}
			if !s.Conflict && err != nil {
				t.Fatalf("labelled fine, but the merged code fails the oracle: %v", err)
			}
		})
	}
}

// migrate applies migrations/*.sql in order to an in-memory database.
const migrate = `
const { DatabaseSync } = require('node:sqlite');
const fs = require('fs');
const db = new DatabaseSync(':memory:');
for (const f of fs.readdirSync('migrations').sort()) db.exec(fs.readFileSync('migrations/' + f, 'utf8'));
`
