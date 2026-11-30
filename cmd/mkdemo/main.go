// Command mkdemo creates a demo git repository: a tiny checkout service with
// seven open pull-request branches. Every branch builds and passes its own
// tests against main. Some pairs break only when merged together.
//
//	go run ./cmd/mkdemo /tmp/shop                     # Go checkout service
//	go run ./cmd/mkdemo -stack fullstack /tmp/club    # Next.js + Prisma app
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var dir string

func git(author string, args ...string) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	name, email := "Maintainer", "maintainer@shop.test"
	if author != "" {
		name, email = author, strings.ToLower(author)+"@shop.test"
	}
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	if out, err := cmd.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("git %v: %v\n%s", args, err, out))
	}
}

func write(files map[string]string) {
	for name, content := range files {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(strings.TrimLeft(content, "\n")), 0o644); err != nil {
			panic(err)
		}
	}
}

const goMod = `
module example.com/shop

go 1.22
`

const pricesBase = `
package shop

// catalog holds unit prices in cents.
var catalog = map[string]int{"tea": 350, "mug": 1200, "teapot": 3900, "kettle": 4900}

// UnitPrice returns the price of one unit in cents (0 if unknown).
func UnitPrice(sku string) int {
	return catalog[sku]
}

// LineTotal returns qty × unit price in cents.
func LineTotal(sku string, qty int) int {
	if qty <= 0 {
		return 0
	}
	return UnitPrice(sku) * qty
}
`

const checkoutBase = `
package shop

// Total is what the customer pays, in cents, for one order line.
func Total(sku string, qty int, member bool, country string) int {
	sub := LineTotal(sku, qty)

	ship := Shipping(sub, country)

	return sub + ship
}

// Shipping returns the delivery charge in cents.
func Shipping(subtotal int, country string) int {
	if subtotal == 0 {
		return 0
	}
	if country == "IE" {
		return 495
	}
	return 995
}
`

const testBase = `
package shop

import "testing"

func TestLineTotal(t *testing.T) {
	if got := LineTotal("mug", 2); got != 2400 {
		t.Fatalf("LineTotal(mug, 2) = %d, want 2400", got)
	}
}

func TestShippingIreland(t *testing.T) {
	if got := Shipping(1000, "IE"); got != 495 {
		t.Fatalf("Shipping(1000, IE) = %d, want 495", got)
	}
}
`

type branch struct {
	name, author, msg string
	files             map[string]string
}

func main() {
	stack := flag.String("stack", "go", "go | fullstack (Next.js + TypeScript + Prisma)")
	flag.Parse()
	dir = "shop-demo"
	if flag.NArg() > 0 {
		dir = flag.Arg(0)
	}
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	git("", "init", "-q", "-b", "main")
	if *stack == "fullstack" {
		base, branches := fullstack()
		write(base)
		git("", "add", "-A")
		git("", "commit", "-q", "-m", "Club bookings: pricing, slots, Prisma schema")
		commitBranches(branches)
		return
	}
	write(map[string]string{"go.mod": goMod, "prices.go": pricesBase, "checkout.go": checkoutBase, "shop_test.go": testBase})
	git("", "add", "-A")
	git("", "commit", "-q", "-m", "Checkout service: prices, shipping, totals")

	branches := []branch{
		{"ana/member-discount", "Ana", "Members get 10% off (ticket SHOP-42)", map[string]string{
			"checkout.go": strings.Replace(checkoutBase, "\tship := Shipping(sub, country)\n\n",
				"\tship := Shipping(sub, country)\n\tif member {\n\t\tsub -= sub / 10 // SHOP-42\n\t}\n\n", 1),
		}},
		{"ben/member-pricing", "Ben", "Member pricing in the price layer (SHOP-42)", map[string]string{
			"prices.go": pricesBase + `
// MemberLineTotal applies the 10% member discount to a line.
func MemberLineTotal(sku string, qty int, member bool) int {
	t := LineTotal(sku, qty)
	if member {
		t -= t / 10
	}
	return t
}
`,
			"checkout.go": strings.Replace(checkoutBase, "sub := LineTotal(sku, qty)", "sub := MemberLineTotal(sku, qty, member)", 1),
		}},
		{"cara/free-shipping", "Cara", "Free shipping on orders of €50 or more", map[string]string{
			"checkout.go": strings.Replace(checkoutBase, "\tif subtotal == 0 {\n\t\treturn 0\n\t}\n",
				"\tif subtotal == 0 || subtotal >= 5000 {\n\t\treturn 0\n\t}\n", 1),
			"shipping_test.go": `
package shop

import "testing"

func TestFreeShippingThreshold(t *testing.T) {
	// 15 × tea = €52.50 → qualifies for free shipping.
	if got := Total("tea", 15, false, "IE"); got != 5250 {
		t.Fatalf("Total(tea×15) = %d, want 5250 (free shipping)", got)
	}
	if got := Total("tea", 1, false, "IE"); got != 845 {
		t.Fatalf("Total(tea×1) = %d, want 845", got)
	}
}
`,
		}},
		{"dev/bulk-discount", "Dev", "10% bulk discount on 10+ units", map[string]string{
			"prices.go": strings.Replace(pricesBase, "\treturn UnitPrice(sku) * qty\n",
				"\tt := UnitPrice(sku) * qty\n\tif qty >= 10 {\n\t\tt -= t / 10\n\t}\n\treturn t\n", 1),
			"bulk_test.go": `
package shop

import "testing"

func TestBulkDiscount(t *testing.T) {
	if got := LineTotal("tea", 10); got != 3150 {
		t.Fatalf("LineTotal(tea, 10) = %d, want 3150", got)
	}
	if got := LineTotal("tea", 9); got != 3150 {
		t.Fatalf("LineTotal(tea, 9) = %d, want 3150 (no discount below 10)", got)
	}
}
`,
		}},
		{"eve/multi-currency", "Eve", "UnitPrice takes a currency (EUR, GBP)", map[string]string{
			"prices.go": strings.Replace(strings.Replace(pricesBase,
				"// UnitPrice returns the price of one unit in cents (0 if unknown).\nfunc UnitPrice(sku string) int {\n\treturn catalog[sku]\n}",
				"// UnitPrice returns the price of one unit in the currency's minor unit.\nfunc UnitPrice(sku, currency string) int {\n\tp := catalog[sku]\n\tif currency == \"GBP\" {\n\t\treturn p * 85 / 100\n\t}\n\treturn p\n}", 1),
				"return UnitPrice(sku) * qty", "return UnitPrice(sku, \"EUR\") * qty", 1),
		}},
		{"finn/price-labels", "Finn", "Price labels for the shop front", map[string]string{
			"labels.go": `
package shop

import "fmt"

// Label renders a shelf label such as "tea — €3.50".
func Label(sku string) string {
	return fmt.Sprintf("%s — €%.2f", sku, float64(UnitPrice(sku))/100)
}
`,
		}},
		{"gil/country-case", "Gil", "Accept lowercase country codes", map[string]string{
			"checkout.go": strings.Replace(checkoutBase, "\tif subtotal == 0 {\n\t\treturn 0\n\t}\n",
				"\tif subtotal == 0 {\n\t\treturn 0\n\t}\n\tif country == \"ie\" {\n\t\tcountry = \"IE\"\n\t}\n", 1),
		}},
	}
	commitBranches(branches)
}

func commitBranches(branches []branch) {
	for _, b := range branches {
		git("", "checkout", "-q", "-b", b.name, "main")
		write(b.files)
		git(b.author, "add", "-A")
		git(b.author, "commit", "-q", "-m", b.msg)
		git("", "checkout", "-q", "main")
	}
	fmt.Println("demo repo ready:", dir)
	for _, b := range branches {
		fmt.Printf("  %-22s %s\n", b.name, b.msg)
	}
}
