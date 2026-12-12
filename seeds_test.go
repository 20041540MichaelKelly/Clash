package clash

import (
	"encoding/json"
	"go/ast"
	"math/rand"
	"strings"
	"testing"
)

func TestSeedInputsOrderAmplifyRecombine(t *testing.T) {
	observed := [][]string{{`"NO"`, "25000", "false"}, {`"DE"`, "1000", "true"}, {`"NO"`, "25000", "false"}}
	got := seedInputs(observed, 3, 40, rand.New(rand.NewSource(1)))
	if strings.Join(got[0], ",") != `"NO",25000,false` || strings.Join(got[1], ",") != `"DE",1000,true` {
		t.Fatalf("observed calls must come first, de-duplicated: %v", got[:2])
	}
	has := func(want string) bool {
		for _, g := range got {
			if strings.Join(g, ",") == want {
				return true
			}
		}
		return false
	}
	if !has(`"NO",25001,false`) || !has(`"DE",999,true`) {
		t.Error("numbers should be amplified by ±1")
	}
	if !has(`"NO",25000,true`) {
		t.Errorf("recombination should mix arguments across call sites: %v", got)
	}
	if len(seedInputs(observed, 3, 2, rand.New(rand.NewSource(1)))) != 2 {
		t.Error("budget must be respected")
	}
}

func TestGoCallSitesHarvestLiteralArguments(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"ship/ship.go": `package ship

type Parcel struct {
	Country string
	grams   int
}

func Cost(country string, grams int, express bool) int { return grams }
func Pack(p Parcel) int { return p.grams }
func use(n int) int { return Cost("IE", n, false) } // n is a variable: skipped
`,
		"ship/ship_test.go": `package ship

import "testing"

func TestCost(t *testing.T) {
	_ = Cost("NO", 25000, false)
	_ = Cost("DE", -5, true)
	_ = Pack(Parcel{Country: "FR", grams: 10})
}
`,
		"cmd/main.go": `package main

import "example.com/m/ship"

func main() { _ = ship.Cost("US", 1000, true); _ = ship.Pack(ship.Parcel{Country: "US"}) }
`,
	})
	c, err := ParseModule(dir)
	if err != nil {
		t.Fatal(err)
	}
	cost := c.Symbols["ship.Cost"]
	var params = cost.Decl.Type.Params.List
	got := goCallSites([]string{dir}, c.Module, "ship", "Cost", []astExpr{params[0].Type, params[0].Type, params[1].Type, params[2].Type}[1:], false)
	joined := map[string]bool{}
	for _, g := range got {
		joined[strings.Join(g, ", ")] = true
	}
	for _, want := range []string{`"NO", 25000, false`, `"DE", -5, true`, `"US", 1000, true`} {
		if !joined[want] {
			t.Errorf("missing call site %s; got %v", want, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("calls with variables must be skipped: %v", got)
	}
	pack := c.Symbols["ship.Pack"]
	pp := goCallSites([]string{dir}, c.Module, "ship", "Pack", []astExpr{pack.Decl.Type.Params.List[0].Type}, false)
	if len(pp) != 2 || pp[0][0] != `Parcel{Country: "US"}` || pp[1][0] != `Parcel{Country: "FR", grams: 10}` {
		t.Errorf("composite literals from other packages lose their qualifier: %v", pp)
	}
}

func TestParseJSLiteral(t *testing.T) {
	cases := map[string]string{
		`'indoor'`:                       `"indoor"`,
		`-2.5`:                           `-2.5`,
		`{ court: 'indoor', hours: 2, }`: `{"court":"indoor","hours":2}`,
		`[1, "a", true, null]`:           `[1,"a",true,null]`,
		"`plain`":                        `"plain"`,
	}
	for in, want := range cases {
		v, ok := parseJSLiteral(in)
		b, _ := json.Marshal(v)
		if !ok || string(b) != want {
			t.Errorf("parseJSLiteral(%s) = %s, %v; want %s", in, b, ok, want)
		}
	}
	for _, bad := range []string{"x", "{a}", "f(1)", "`a${b}`", "1 + 2"} {
		if _, ok := parseJSLiteral(bad); ok {
			t.Errorf("%q is not a literal", bad)
		}
	}
}

func TestTSCallSites(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"package.json": "{}",
		"src/price.ts": "export function quote(court: string, hours: number, member: boolean) { return 1 }\n",
		"src/price.test.ts": `import { quote } from './price.ts';
quote('indoor', 1, false);
quote("outdoor", 2.5, true);
quote(court, 1, false); // variable: skipped
obj.quote('x', 1, true); // method: skipped
`,
	})
	got := tsCallSites([]string{dir}, "quote", 3)
	if len(got) != 2 || strings.Join(got[0], ",") != `"indoor",1,false` || strings.Join(got[1], ",") != `"outdoor",2.5,true` {
		t.Fatalf("got %v", got)
	}
}

type astExpr = ast.Expr
