package bench

import "strings"

// All is ClashBench: 12 broken merges and 8 that are fine. Every merge is
// free of textual conflicts, so git alone would accept all of them.
var All = []Scenario{
	dupFunc(), dupMethod(), buildRename(), testThreshold(), lostRefactor(),
	nordic("callsite-harvest", "a test calls Cost with the triggering zone and weight", `"EU-NORTH", 40`, `"US", 2`),
	nordic("callsite-amplify", "a test calls Cost at the threshold; one more kilogram triggers", `"EU-NORTH", 30`, `"US", 2`),
	nordic("callsite-recombine", "the zone and the weight come from different calls", `"EU-NORTH", 2`, `"US", 35`),
	conjunctionVAT(), literalMap(), tsDup(), sqlColumn(),
	negRename(), negAdditive(), negPrecedence(), negShape(), negSameChange(), negIndependent(), negMethodShape(), negNondeterministic(),
}

// ---- broken merges ----

func dupFunc() Scenario {
	base := `package pricing

// Total is the price in cents of qty items.
func Total(unit, qty int, member bool) int {
	t := unit * qty
	// adjustments
	// end
	return t
}
`
	return Scenario{
		Name: "dup-func", Purpose: "duplicate: both branches add the member discount, in different places", Conflict: true, Layer: "behaviour",
		Base:  withMod(map[string]string{"pricing/total.go": base}),
		Left:  map[string]string{"pricing/total.go": strings.Replace(base, "\tt := unit * qty\n", "\tt := unit * qty\n\tif member {\n\t\tt -= t / 10\n\t}\n", 1)},
		Right: map[string]string{"pricing/total.go": strings.Replace(base, "\t// end\n", "\t// end\n\tif member {\n\t\tt -= t / 10\n\t}\n", 1)},
	}
}

func dupMethod() Scenario {
	base := `package cart

type Cart struct {
	items []string
	total int
}

func (c *Cart) Add(item string, price int) {
	c.items = append(c.items, item)
	// pricing
	c.total += price
}
`
	return Scenario{
		Name: "dup-method", Purpose: "duplicate inside a method that returns nothing: only the receiver's state shows it", Conflict: true, Layer: "behaviour",
		Base:  withMod(map[string]string{"cart/cart.go": base}),
		Left:  map[string]string{"cart/cart.go": strings.Replace(base, "\tc.total += price\n", "\tc.total += price - price/10\n", 1)},
		Right: map[string]string{"cart/cart.go": strings.Replace(base, "\tc.items = append", "\tprice -= price / 10\n\tc.items = append", 1)},
	}
}

func buildRename() Scenario {
	label := `package pricing

import "fmt"

// Label formats cents as a price.
func Label(c int) string { return fmt.Sprintf("%d.%02d", c/100, c%100) }
`
	shop := `package shop

import "example.com/m/pricing"

func Line(name string, c int) string { return name + " " + pricing.Label(c) }
`
	return Scenario{
		Name: "build-rename", Purpose: "build: one branch renames a function the other starts calling", Conflict: true, Layer: "build",
		Base: withMod(map[string]string{"pricing/label.go": label, "shop/shop.go": shop}),
		Left: map[string]string{
			"pricing/label.go": strings.Replace(strings.Replace(label, "func Label", "func FormatCents", 1), "// Label", "// FormatCents", 1),
			"shop/shop.go":     strings.Replace(shop, "pricing.Label", "pricing.FormatCents", 1),
		},
		Right: map[string]string{"shop/receipt.go": `package shop

import "example.com/m/pricing"

func Total(c int) string { return "TOTAL " + pricing.Label(c) }
`},
	}
}

func testThreshold() Scenario {
	free := `package ship

// Free reports whether an order ships free.
func Free(total int) bool { return total >= 5000 }
`
	test := `package ship

import "testing"

func TestFree(t *testing.T) {
	if !Free(5000) || Free(4999) {
		t.Fatal("free shipping starts at 50.00")
	}
}
`
	return Scenario{
		Name: "test-threshold", Purpose: "test: one branch moves a threshold, the other adds a test at the old one", Conflict: true, Layer: "tests",
		Base: withMod(map[string]string{"ship/free.go": free, "ship/free_test.go": test}),
		Left: map[string]string{
			"ship/free.go":      strings.Replace(free, "5000", "6000", 1),
			"ship/free_test.go": strings.NewReplacer("5000", "6000", "4999", "5999", "50.00", "60.00").Replace(test),
		},
		Right: map[string]string{"ship/promo_test.go": `package ship

import "testing"

func TestPromoOrderShipsFree(t *testing.T) {
	if !Free(5500) {
		t.Fatal("a 55.00 promo order should ship free")
	}
}
`},
	}
}

func lostRefactor() Scenario {
	base := `package fees

func rate(a int) int {
	// tiers
	return 10
}

// Fee is the card fee in cents for an amount in cents.
func Fee(a int) int {
	return a * rate(a) / 100
}
`
	return Scenario{
		Name: "lost-refactor", Purpose: "lost update: one branch fixes a helper, the other inlines the old helper", Conflict: true, Layer: "behaviour",
		Base:  withMod(map[string]string{"fees/fees.go": base}),
		Left:  map[string]string{"fees/fees.go": strings.Replace(base, "\t// tiers\n", "\t// tiers\n\tif a > 1000 {\n\t\treturn 5\n\t}\n", 1)},
		Right: map[string]string{"fees/fees.go": strings.Replace(base, "\treturn a * rate(a) / 100\n", "\treturn a / 10 // the rate is always 10%\n", 1)},
	}
}

// nordic is a duplicate surcharge that only shows for a heavy parcel to a
// Nordic zone. Whether a zone is Nordic is decided by a helper predicate in
// another package (a prefix test, not a comparison), so neither the
// shipping package's literals, nor its branch conditions, nor random
// strings reach a Nordic zone; only calls elsewhere in the code do.
func nordic(name, purpose, call1, call2 string) Scenario {
	cost := `package ship

import "example.com/m/zones"

// Cost is the shipping cost in cents for a parcel of kg kilograms.
func Cost(zone string, kg int) int {
	c := 500 + 100*kg
	if zones.IsNordic(zone) {
		c += 400
	}
	// surcharges
	// end
	return c
}
`
	return Scenario{
		Name: name, Purpose: "call-site seeding: " + purpose, Conflict: true, Layer: "behaviour",
		Base: withMod(map[string]string{
			"zones/zones.go": `package zones

import "strings"

// IsNordic reports whether a zone code is in the Nordic region.
func IsNordic(zone string) bool { return strings.HasPrefix(zone, "EU-N") }
`,
			"ship/ship.go": cost,
			"checkout/checkout.go": `package checkout

import "example.com/m/ship"

func Quote(zone string, kg int) int { return ship.Cost(zone, kg) }
`,
			"checkout/checkout_test.go": `package checkout

import (
	"testing"

	"example.com/m/ship"
)

func TestQuotes(t *testing.T) {
	_ = ship.Cost(` + call1 + `)
	_ = ship.Cost(` + call2 + `)
}
`,
		}),
		Left:  map[string]string{"ship/ship.go": strings.Replace(cost, "\t\tc += 400\n", "\t\tc += 400\n\t\tif kg > 30 {\n\t\t\tc += 1500\n\t\t}\n", 1)},
		Right: map[string]string{"ship/ship.go": strings.Replace(cost, "\t// end\n", "\t// end\n\tif zones.IsNordic(zone) && kg > 30 {\n\t\tc += 1500\n\t}\n", 1)},
	}
}

func conjunctionVAT() Scenario {
	base := `package tax

// VAT in cents for an order of cents.
func VAT(country string, cents int, business bool) int {
	// relief
	if business {
		return 0
	}
	// rates
	return cents * 23 / 100
}
`
	relief := "\tif country == \"NO\" && cents >= 25000 {\n\t\tcents -= 2500\n\t}\n"
	return Scenario{
		Name: "conjunction-vat", Purpose: "condition seeding: the relief is applied twice only for \"NO\", at least 27500 cents, and not business", Conflict: true, Layer: "behaviour",
		Base:  withMod(map[string]string{"tax/vat.go": base}),
		Left:  map[string]string{"tax/vat.go": strings.Replace(base, "\t// relief\n", "\t// relief\n"+relief, 1)},
		Right: map[string]string{"tax/vat.go": strings.Replace(base, "\t// rates\n", relief+"\t// rates\n", 1)},
	}
}

func literalMap() Scenario {
	base := `package tax

var rates = map[string]int{"NO": 25, "IE": 23, "DE": 19}

// Rate is the VAT rate for a country, in percent.
func Rate(country string) int {
	r, ok := rates[country]
	if !ok {
		r = 20
	}
	// reductions
	// end
	return r
}
`
	return Scenario{
		Name: "literal-map", Purpose: "literal seeding: the triggering country is only a map key in the package, never compared", Conflict: true, Layer: "behaviour",
		Base: withMod(map[string]string{"tax/rate.go": base}),
		Left: map[string]string{
			"tax/rate.go":    strings.Replace(base, "\t// reductions\n", "\t// reductions\n\tr -= reduced[country]\n", 1),
			"tax/reduced.go": "package tax\n\n// reduced is the 2027 cut to Norway's rate.\nvar reduced = map[string]int{\"NO\": 10}\n",
		},
		Right: map[string]string{
			"tax/rate.go": strings.Replace(base, "\t// end\n", "\t// end\n\tr -= cuts[country]\n", 1),
			"tax/cuts.go": "package tax\n\n// cuts lowers Norway's rate from 2027.\nvar cuts = map[string]int{\"NO\": 10}\n",
		},
	}
}

func tsDup() Scenario {
	base := `export function total(unit: number, qty: number, member: boolean): number {
  let t = unit * qty;
  // adjustments
  // end
  return t;
}
`
	disc := "  if (member) t -= Math.floor(t / 10);\n"
	return Scenario{
		Name: "ts-dup", Purpose: "duplicate in TypeScript", Conflict: true, Layer: "behaviour",
		Base:  map[string]string{"package.json": `{"name":"shop","type":"module"}` + "\n", "src/total.ts": base},
		Left:  map[string]string{"src/total.ts": strings.Replace(base, "  let t = unit * qty;\n", "  let t = unit * qty;\n"+disc, 1)},
		Right: map[string]string{"src/total.ts": strings.Replace(base, "  // end\n", "  // end\n"+disc, 1)},
	}
}

func sqlColumn() Scenario {
	return Scenario{
		Name: "sql-column", Purpose: "database: both branches add the same column in new migrations", Conflict: true, Layer: "database",
		Base: map[string]string{
			"package.json":            `{"name":"club","type":"module"}` + "\n",
			"migrations/001_init.sql": "CREATE TABLE members (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n",
		},
		Left:  map[string]string{"migrations/002_member_phone.sql": "ALTER TABLE members ADD COLUMN phone TEXT;\n"},
		Right: map[string]string{"migrations/002_sms_reminders.sql": "ALTER TABLE members ADD COLUMN phone TEXT;\nCREATE TABLE reminders (member_id INTEGER, at TEXT);\n"},
	}
}

// ---- merges that are fine ----

func negRename() Scenario {
	total := `package stats

// Total adds up cleaned values.
func Total(xs []int) int {
	s := 0
	for _, x := range xs {
		s += clean(x)
	}
	return s
}
`
	helper := `package stats

func clean(x int) int {
	return x
}
`
	return Scenario{
		Name: "ok-rename", Purpose: "a pure rename on one branch, a behaviour change on the other", Conflict: false,
		Base:  withMod(map[string]string{"stats/total.go": total, "stats/clean.go": helper}),
		Left:  map[string]string{"stats/total.go": strings.NewReplacer("Total", "Sum").Replace(total)},
		Right: map[string]string{"stats/clean.go": strings.Replace(helper, "\treturn x\n", "\tif x < 0 {\n\t\treturn 0\n\t}\n\treturn x\n", 1)},
	}
}

func negAdditive() Scenario {
	base := `package pricing

// Total is the order total in cents.
func Total(items int) int {
	t := items * 1000
	// coupons
	// fees
	return t
}
`
	return Scenario{
		Name: "ok-additive", Purpose: "independent effects that add up: a coupon and a service charge", Conflict: false,
		Base:  withMod(map[string]string{"pricing/total.go": base}),
		Left:  map[string]string{"pricing/total.go": strings.Replace(base, "\t// coupons\n", "\t// coupons\n\tt -= 100\n", 1)},
		Right: map[string]string{"pricing/total.go": strings.Replace(base, "\t// fees\n", "\t// fees\n\tt += 250\n", 1)},
	}
}

func negPrecedence() Scenario {
	base := `package ship

// Rate is the shipping cost in cents.
func Rate(country string, kg int) int {
	// exceptions
	// standard
	return 400 + 100*kg
}
`
	return Scenario{
		Name: "ok-precedence", Purpose: "a special case on one branch, a new general rate on the other", Conflict: false,
		Base:  withMod(map[string]string{"ship/rate.go": base}),
		Left:  map[string]string{"ship/rate.go": strings.Replace(base, "\t// exceptions\n", "\t// exceptions\n\tif country == \"IE\" {\n\t\treturn 0\n\t}\n", 1)},
		Right: map[string]string{"ship/rate.go": strings.Replace(base, "\treturn 400 + 100*kg\n", "\treturn 450 + 120*kg\n", 1)},
	}
}

func negShape() Scenario {
	base := `package flags

type Set struct {
	Name string
	// options
	// below
	exitOnError bool
}

func New(name string) *Set {
	s := &Set{Name: name}
	// done
	return s
}
`
	return Scenario{
		Name: "ok-shape", Purpose: "one branch adds struct fields, the other removes one (found replaying spf13/pflag)", Conflict: false,
		Base: withMod(map[string]string{"flags/flags.go": base}),
		Left: map[string]string{"flags/flags.go": strings.NewReplacer(
			"\tName string\n", "\tName   string\n\tSorted bool\n",
			"\t// done\n", "\ts.Sorted = true\n\t// done\n").Replace(base)},
		Right: map[string]string{"flags/flags.go": strings.Replace(base, "\texitOnError bool\n", "", 1)},
	}
}

func negSameChange() Scenario {
	base := `package pricing

func Round(c int) int {
	return c / 5 * 5
}
`
	fixed := strings.Replace(base, "c / 5 * 5", "(c + 2) / 5 * 5", 1)
	return Scenario{
		Name: "ok-same-change", Purpose: "both branches make the identical fix (a cherry-pick)", Conflict: false,
		Base:  withMod(map[string]string{"pricing/round.go": base}),
		Left:  map[string]string{"pricing/round.go": fixed},
		Right: map[string]string{"pricing/round.go": fixed},
	}
}

func negIndependent() Scenario {
	return Scenario{
		Name: "ok-independent", Purpose: "changes in unrelated packages", Conflict: false,
		Base: withMod(map[string]string{
			"pricing/p.go": "package pricing\n\nfunc Unit() int { return 1000 }\n",
			"labels/l.go":  "package labels\n\nfunc Title(s string) string { return s }\n",
		}),
		Left:  map[string]string{"pricing/p.go": "package pricing\n\nfunc Unit() int { return 1200 }\n"},
		Right: map[string]string{"labels/l.go": "package labels\n\nimport \"strings\"\n\nfunc Title(s string) string { return strings.ToUpper(s) }\n"},
	}
}

func negMethodShape() Scenario {
	base := `package cart

type Cart struct {
	items []string
	// counters
	total int
}

func (c *Cart) Add(item string, price int) {
	c.items = append(c.items, item)
	// pricing
	c.total += price
}
`
	return Scenario{
		Name: "ok-method-shape", Purpose: "one branch adds a counter field to a receiver, the other changes the total", Conflict: false,
		Base: withMod(map[string]string{"cart/cart.go": base}),
		Left: map[string]string{"cart/cart.go": strings.NewReplacer(
			"\t// counters\n", "\t// counters\n\tcount int\n",
			"\tc.items = append(c.items, item)\n", "\tc.count++\n\tc.items = append(c.items, item)\n").Replace(base)},
		Right: map[string]string{"cart/cart.go": strings.Replace(base, "\tc.total += price\n", "\tc.total += price + price*23/100\n", 1)},
	}
}

func negNondeterministic() Scenario {
	base := `package ids

import "time"

// Stamp makes an id from a prefix and the clock.
func Stamp(p string) string {
	// format
	// clock
	return p + "-" + time.Now().Format("150405.000000000")
}
`
	return Scenario{
		Name: "ok-nondeterministic", Purpose: "both branches change a function whose output depends on the clock", Conflict: false,
		Base:  withMod(map[string]string{"ids/ids.go": base}),
		Left:  map[string]string{"ids/ids.go": strings.Replace(base, "\t// format\n", "\t// format\n\tp = \"id\" + p\n", 1)},
		Right: map[string]string{"ids/ids.go": strings.Replace(base, `p + "-" +`, `p + "_" +`, 1)},
	}
}
