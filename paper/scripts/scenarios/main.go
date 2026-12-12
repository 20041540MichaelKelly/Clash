// Command scenarios writes ClashBench's scenario table for the paper.
//
//	go run ./paper/scripts/scenarios > paper/generated/tab_scenarios.tex
package main

import (
	"fmt"
	"strings"

	"github.com/20041540MichaelKelly/clash/bench"
)

func main() {
	esc := strings.NewReplacer("&", `\&`, "%", `\%`, "_", `\_`, "#", `\#`, `"`, "``")
	for _, s := range bench.All {
		label := "fine"
		if s.Conflict {
			label = s.Layer
		}
		purpose := esc.Replace(s.Purpose)
		// close the opening quotes LaTeX-style: every second `` becomes ''
		parts := strings.Split(purpose, "``")
		for i := 2; i < len(parts); i += 2 {
			parts[i] = "''" + parts[i]
		}
		var b strings.Builder
		for i, p := range parts {
			if i > 0 && i%2 == 1 {
				b.WriteString("``")
			}
			b.WriteString(p)
		}
		fmt.Printf("\\textsf{%s} & %s & %s \\\\\n", s.Name, label, strings.ReplaceAll(b.String(), "''''", "''"))
	}
}
