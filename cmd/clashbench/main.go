// Command clashbench runs Clash over ClashBench under different
// configurations and random seeds, and writes one CSV row per run.
//
//	clashbench -configs full,no-callsites -seeds 5 -out results.csv
//	clashbench -configs full -inputs 10,25,50,100,200 -seeds 5 -out budget.csv
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/20041540MichaelKelly/clash"
	"github.com/20041540MichaelKelly/clash/bench"
)

// configs are ablations: each turns off one design choice.
var configs = map[string]func(*clash.Options){
	"full":          func(o *clash.Options) {},
	"no-callsites":  func(o *clash.Options) { o.NoCallSites = true },
	"no-literals":   func(o *clash.Options) { o.NoLiterals = true },
	"no-conditions": func(o *clash.Options) { o.NoConditions = true },
	"random-only":   func(o *clash.Options) { o.NoCallSites, o.NoLiterals, o.NoConditions = true, true, true },
	"no-methods":    func(o *clash.Options) { o.NoMethods = true },
	"no-renames":    func(o *clash.Options) { o.NoRenames = true },
	"no-compfilter": func(o *clash.Options) { o.NoCompFilter = true },
	"no-shapeproj":  func(o *clash.Options) { o.NoShapeProj = true },
	"merge-graph":   func(o *clash.Options) { o.MergeGraph = true },
	"no-prefilter":  func(o *clash.Options) { o.NoPrefilter = true },
}

func main() {
	cfgList := flag.String("configs", "full", "comma-separated configurations, or all")
	seeds := flag.Int("seeds", 1, "random seeds per configuration (1..N)")
	inputs := flag.String("inputs", "200", "comma-separated input budgets")
	only := flag.String("scenarios", "", "comma-separated scenario names (default all)")
	out := flag.String("out", "", "CSV file to append to (default stdout)")
	workers := flag.Int("j", 2, "runs in parallel")
	flag.Parse()

	var names []string
	if *cfgList == "all" {
		names = []string{"full", "no-callsites", "no-literals", "no-conditions", "random-only", "no-methods", "no-renames", "no-compfilter", "no-shapeproj", "merge-graph", "no-prefilter"}
	} else {
		names = strings.Split(*cfgList, ",")
	}
	for _, n := range names {
		if configs[n] == nil {
			fail(fmt.Errorf("unknown configuration %q", n))
		}
	}
	var budgets []int
	for _, s := range strings.Split(*inputs, ",") {
		n, err := strconv.Atoi(s)
		if err != nil {
			fail(err)
		}
		budgets = append(budgets, n)
	}

	root, err := os.MkdirTemp("", "clashbench-")
	if err != nil {
		fail(err)
	}
	defer os.RemoveAll(root)
	var scenarios []bench.Scenario
	for _, s := range bench.All {
		if *only != "" && !strings.Contains(","+*only+",", ","+s.Name+",") {
			continue
		}
		if err := s.Build(filepath.Join(root, s.Name)); err != nil {
			fail(err)
		}
		scenarios = append(scenarios, s)
	}

	w := csv.NewWriter(os.Stdout)
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fail(err)
		}
		defer f.Close()
		w = csv.NewWriter(f)
		if st, _ := f.Stat(); st.Size() == 0 {
			_ = w.Write(header)
		}
	} else {
		_ = w.Write(header)
	}

	type job struct {
		s      bench.Scenario
		cfg    string
		seed   int
		budget int
	}
	jobs := make(chan job)
	var mu sync.Mutex
	var wg sync.WaitGroup
	total, done := len(scenarios)*len(names)**seeds*len(budgets), 0
	for i := 0; i < *workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				row := run(filepath.Join(root, j.s.Name), j.s, j.cfg, j.seed, j.budget)
				mu.Lock()
				done++
				_ = w.Write(row)
				w.Flush()
				fmt.Fprintf(os.Stderr, "  [%d/%d] %-20s %-14s seed=%d inputs=%d %s\n", done, total, j.s.Name, j.cfg, j.seed, j.budget, row[6])
				mu.Unlock()
			}
		}()
	}
	for _, cfg := range names {
		for _, b := range budgets {
			for seed := 1; seed <= *seeds; seed++ {
				for _, s := range scenarios {
					jobs <- job{s, cfg, seed, b}
				}
			}
		}
	}
	close(jobs)
	wg.Wait()
	w.Flush()
}

var header = []string{"scenario", "conflict", "layer", "config", "seed", "inputs", "status", "found_layer", "kind",
	"flagged", "correct", "seconds", "probed", "generated", "seeded", "conditions", "interacting", "reachable"}

func run(repo string, s bench.Scenario, cfg string, seed, budget int) []string {
	ws, err := clash.NewWorkspace(clash.Git{Dir: repo})
	if err != nil {
		fail(err)
	}
	defer ws.Close()
	opt := clash.DefaultOptions()
	opt.Inputs, opt.Seed = budget, int64(seed)
	configs[cfg](&opt)
	start := time.Now()
	r, err := clash.NewAnalyzer(ws, opt).AnalyzePair("left", "right")
	secs := time.Since(start).Seconds()
	if err != nil {
		return []string{s.Name, strconv.FormatBool(s.Conflict), s.Layer, cfg, strconv.Itoa(seed), strconv.Itoa(budget),
			"error: " + err.Error(), "", "", "", "false", fmt.Sprintf("%.2f", secs), "0", "0", "0", "0", "0", "0"}
	}
	flagged := r.Status.Severe() || r.Status == clash.StatusDivergent
	layer, kind := "", ""
	for _, f := range r.Findings {
		if f.Severity != clash.Info {
			layer, kind = string(f.Layer), f.Kind
			break
		}
	}
	correct := flagged == s.Conflict && (!s.Conflict || layer == s.Layer)
	return []string{s.Name, strconv.FormatBool(s.Conflict), s.Layer, cfg, strconv.Itoa(seed), strconv.Itoa(budget),
		string(r.Status), layer, kind, strconv.FormatBool(flagged), strconv.FormatBool(correct), fmt.Sprintf("%.2f", secs),
		strconv.Itoa(r.Probed), strconv.Itoa(r.Stats.Inputs), strconv.Itoa(r.Stats.Seeded), strconv.Itoa(r.Stats.Conditions),
		strconv.Itoa(r.Stats.Interacting), strconv.Itoa(r.Stats.Reachable)}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "clashbench:", err)
	os.Exit(1)
}
