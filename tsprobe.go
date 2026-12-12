package clash

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"
)

// tsGen produces JSON values for TypeScript parameter types.
type tsGen struct {
	rnd  *rand.Rand
	code *Code
	file string
	strs []string
	nums []float64
}

type tsType func() any

var errUnsupported = fmt.Errorf("unsupported type")

func (g *tsGen) str() any {
	pool := append([]string{"", "a", "hello world", "UPPER", "ünïcødé", "123"}, g.strs...)
	return pool[g.rnd.Intn(len(pool))]
}

func (g *tsGen) num() any {
	pool := append([]float64{0, 1, 2, 3, 5, 10, 99, 100, 1000, -1, 0.5, 2.5}, g.nums...)
	v := pool[g.rnd.Intn(len(pool))]
	switch g.rnd.Intn(6) {
	case 0:
		v = float64(g.rnd.Intn(2000))
	case 1:
		v = v + 1
	case 2:
		if v > 0 {
			v = v - 1
		}
	}
	return v
}

func (g *tsGen) anyVal() any {
	switch g.rnd.Intn(3) {
	case 0:
		return g.str()
	case 1:
		return g.num()
	}
	return g.rnd.Intn(2) == 0
}

// compile turns a type expression into a generator.
func (g *tsGen) compile(t string, depth int) (tsType, error) {
	t = strings.TrimSpace(t)
	if depth > 5 || t == "" {
		return nil, errUnsupported
	}
	if alts := splitTop(t, '|'); len(alts) > 1 {
		var gens []tsType
		for _, a := range alts {
			gt, err := g.compile(a, depth+1)
			if err != nil {
				return nil, err
			}
			gens = append(gens, gt)
		}
		return func() any { return gens[g.rnd.Intn(len(gens))]() }, nil
	}
	if strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")") && matchClose(t, 0) == len(t) {
		return g.compile(t[1:len(t)-1], depth+1)
	}
	if strings.HasSuffix(t, "[]") {
		el, err := g.compile(t[:len(t)-2], depth+1)
		if err != nil {
			return nil, err
		}
		return g.array(el), nil
	}
	for _, w := range []string{"Array<", "ReadonlyArray<"} {
		if strings.HasPrefix(t, w) && strings.HasSuffix(t, ">") {
			el, err := g.compile(t[len(w):len(t)-1], depth+1)
			if err != nil {
				return nil, err
			}
			return g.array(el), nil
		}
	}
	if strings.HasPrefix(t, "readonly ") {
		return g.compile(t[9:], depth+1)
	}
	if strings.HasPrefix(t, "Record<") && strings.HasSuffix(t, ">") {
		parts := splitTop(t[7:len(t)-1], ',')
		if len(parts) != 2 {
			return nil, errUnsupported
		}
		kg, err := g.compile(parts[0], depth+1)
		if err != nil {
			return nil, err
		}
		vg, err := g.compile(parts[1], depth+1)
		if err != nil {
			return nil, err
		}
		return func() any {
			m := map[string]any{}
			for i := 0; i < g.rnd.Intn(3); i++ {
				m[fmt.Sprint(kg())] = vg()
			}
			return m
		}, nil
	}
	if (t[0] == '\'' || t[0] == '"') && len(t) >= 2 {
		v := t[1 : len(t)-1]
		return func() any { return v }, nil
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil {
		return func() any { return f }, nil
	}
	switch t {
	case "string":
		return g.str, nil
	case "number":
		return g.num, nil
	case "boolean":
		return func() any { return g.rnd.Intn(2) == 0 }, nil
	case "true":
		return func() any { return true }, nil
	case "false":
		return func() any { return false }, nil
	case "null":
		return func() any { return nil }, nil
	case "undefined", "void":
		return func() any { return nil }, nil
	case "any", "unknown":
		return g.anyVal, nil
	}
	if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
		return g.object(t[1:len(t)-1], depth)
	}
	// Named type in this file or imported.
	if isTSIdent(t) {
		s := g.lookupType(t)
		if s == nil {
			return nil, errUnsupported
		}
		text := strings.TrimSpace(s.Text)
		text = strings.TrimPrefix(text, "export ")
		text = strings.TrimPrefix(text, "declare ")
		if strings.HasPrefix(text, "interface ") {
			ob := strings.IndexByte(text, '{')
			if ob < 0 || strings.Contains(text[:ob], " extends ") {
				return nil, errUnsupported
			}
			return g.object(strings.TrimSpace(text[ob+1:strings.LastIndexByte(text, '}')]), depth)
		}
		if strings.HasPrefix(text, "type ") {
			eq := strings.IndexByte(text, '=')
			if eq < 0 || strings.Contains(text[:eq], "<") {
				return nil, errUnsupported
			}
			return g.compile(strings.TrimSuffix(strings.TrimSpace(text[eq+1:]), ";"), depth+1)
		}
	}
	return nil, errUnsupported
}

func isTSIdent(s string) bool {
	if s == "" || !isIdentStart(s[0]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isIdentPart(s[i]) {
			return false
		}
	}
	return true
}

func (g *tsGen) lookupType(name string) *Symbol {
	if s := g.code.Symbols[tsKey(g.file, name)]; s != nil && s.Kind == "type" {
		return s
	}
	// Imported: find any type symbol with this name that the file references.
	for _, s := range g.code.Symbols {
		if s.Lang == "ts" && s.Kind == "type" && s.Name == name {
			return s
		}
	}
	return nil
}

func (g *tsGen) array(el tsType) tsType {
	return func() any {
		n := g.rnd.Intn(4)
		out := make([]any, n)
		for i := range out {
			out[i] = el()
		}
		return out
	}
}

func (g *tsGen) object(body string, depth int) (tsType, error) {
	type field struct {
		name     string
		gen      tsType
		optional bool
	}
	var fields []field
	members := splitTop(body, ';')
	if len(members) <= 1 {
		members = splitTop(body, ',')
	}
	for _, m := range members {
		m = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m), "readonly "))
		if m == "" {
			continue
		}
		colon := topIndex(m, ':')
		if colon < 0 || strings.Contains(m[:colon], "(") || strings.Contains(m[:colon], "[") {
			return nil, errUnsupported // methods, index signatures
		}
		name := strings.TrimSpace(m[:colon])
		opt := strings.HasSuffix(name, "?")
		name = strings.Trim(strings.TrimSuffix(name, "?"), `'"`)
		gt, err := g.compile(m[colon+1:], depth+1)
		if err != nil {
			return nil, err
		}
		fields = append(fields, field{name, gt, opt})
	}
	return func() any {
		obj := map[string]any{}
		for _, f := range fields {
			if f.optional && g.rnd.Intn(3) == 0 {
				continue
			}
			obj[f.name] = f.gen()
		}
		return obj
	}, nil
}

// defaultGen infers a generator from a JS default value (untyped params).
func (g *tsGen) defaultGen(def string) tsType {
	def = strings.TrimSpace(def)
	switch {
	case def == "true" || def == "false":
		return func() any { return g.rnd.Intn(2) == 0 }
	case len(def) > 1 && (def[0] == '\'' || def[0] == '"' || def[0] == '`'):
		return g.str
	}
	if _, err := strconv.ParseFloat(def, 64); err == nil {
		return g.num
	}
	return nil
}

// BuildTSProbe prepares inputs for an exported TS/JS function, or nil.
func BuildTSProbe(merged *Code, key string, cfg ProbeConfig) *ProbeSpec {
	n := cfg.Inputs
	s := merged.Symbols[key]
	if s == nil || s.Lang != "ts" || s.Kind != "func" || s.ExportAs == "" || s.TSSig == "<generic>" ||
		strings.HasSuffix(s.File, ".tsx") || strings.HasSuffix(s.File, ".jsx") {
		return nil
	}
	h := fnv.New64a()
	h.Write([]byte(key))
	g := &tsGen{rnd: rand.New(rand.NewSource(int64(h.Sum64()) ^ cfg.Seed)), code: merged, file: s.File}
	// Literals from this file and the files it references.
	files := map[string]bool{s.File: true}
	for _, r := range s.Refs {
		if f, _ := splitTSKey(r); strings.HasPrefix(r, "ts:") {
			files[f] = true
		}
	}
	seenS, seenN := map[string]bool{}, map[float64]bool{}
	for _, f := range sortedKeys(files) {
		if !cfg.Literals {
			break
		}
		l := merged.TSLits[f]
		for _, x := range l.strs {
			if !seenS[x] && !strings.ContainsAny(x, "/\\") {
				seenS[x] = true
				g.strs = append(g.strs, x)
			}
		}
		for _, x := range l.nums {
			for _, v := range []float64{x, x - 1, x + 1} {
				if !seenN[v] {
					seenN[v] = true
					g.nums = append(g.nums, v)
				}
			}
		}
	}
	sort.Strings(g.strs)
	sort.Float64s(g.nums)

	var gens []tsType
	var optional []bool
	for _, p := range s.TSParams {
		if p.Rest {
			return nil
		}
		var gt tsType
		var err error
		switch {
		case p.Type != "":
			gt, err = g.compile(p.Type, 0)
		case p.Default != "":
			gt = g.defaultGen(p.Default)
			if gt == nil {
				err = errUnsupported
			}
		default:
			gt = g.anyVal // plain JS, untyped
		}
		if err != nil {
			return nil
		}
		gens = append(gens, gt)
		optional = append(optional, p.Optional)
	}
	p := &ProbeSpec{Key: key, Lang: "ts", Name: s.Name, File: s.File, Export: s.ExportAs, Sig: s.TSSig}
	seen := map[string]bool{}
	if cfg.CallSites {
		observed := tsCallSites(cfg.Dirs, s.Name, len(gens))
		for _, args := range seedInputs(observed, len(gens), n, g.rnd) {
			js := "[" + strings.Join(args, ",") + "]"
			if seen[js] {
				continue
			}
			seen[js] = true
			p.Calls = append(p.Calls, js)
			p.Inputs = append(p.Inputs, strings.Join(args, ", "))
		}
		p.Seeded = len(p.Calls)
	}
	for tries := 0; len(p.Calls) < n && tries < n*6; tries++ {
		args := make([]any, 0, len(gens))
		for i, gt := range gens {
			if optional[i] && g.rnd.Intn(4) == 0 && i == len(gens)-1 {
				break // omit a trailing optional argument
			}
			args = append(args, gt())
		}
		b, err := json.Marshal(args)
		if err != nil {
			return nil
		}
		js := string(b)
		if seen[js] {
			continue
		}
		seen[js] = true
		p.Calls = append(p.Calls, js)
		p.Inputs = append(p.Inputs, strings.TrimSuffix(strings.TrimPrefix(js, "["), "]"))
	}
	if len(p.Calls) == 0 {
		return nil
	}
	return p
}

// compatibleTS: the function exists with the same parameter list and every
// type it mentions is unchanged.
func (p *ProbeSpec) compatibleTS(c, merged *Code) bool {
	s := c.Symbols[p.Key]
	if s == nil || s.Kind != "func" || s.TSSig != p.Sig || s.ExportAs != p.Export {
		return false
	}
	ms := merged.Symbols[p.Key]
	for _, r := range ms.Refs {
		if rs := merged.Symbols[r]; rs != nil && rs.Kind == "type" {
			if cs := c.Symbols[r]; cs == nil || cs.Hash != rs.Hash {
				return false
			}
		}
	}
	return true
}

type tsProbeSpec struct {
	Key    string   `json:"key"`
	File   string   `json:"file"`
	Export string   `json:"export"`
	Inputs []string `json:"inputs"`
}

// RunTSProbes runs probes in a checkout through the Node runner.
func RunTSProbes(dir string, probes []*ProbeSpec) (map[string][]string, error) {
	res := map[string][]string{}
	if len(probes) == 0 {
		return res, nil
	}
	var spec []tsProbeSpec
	for _, p := range probes {
		spec = append(spec, tsProbeSpec{p.Key, dir + "/" + p.File, p.Export, p.Calls})
	}
	var out map[string]struct {
		Results []string `json:"results"`
		Error   string   `json:"error"`
	}
	if err := nodeJSON(dir, "probe.mjs", spec, 3*time.Minute, &out); err != nil {
		return res, err
	}
	var errs []string
	for _, p := range probes {
		r := out[p.Key]
		if r.Error != "" {
			errs = append(errs, p.Name+": "+r.Error)
			continue
		}
		res[p.Key] = r.Results
	}
	if len(errs) > 0 {
		return res, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return res, nil
}
