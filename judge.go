package clash

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Behaviour kinds, most severe first. The first three break the merge; the
// last three need a person to decide.
const (
	KindDuplicate    = "duplicate"    // same change made twice; the merge applies it twice
	KindLost         = "lost"         // a branch's change vanishes in the merge
	KindUnexpected   = "unexpected"   // neither branch changes it, the merge does
	KindInterference = "interference" // one branch changes it, the other alters that change
	KindStacked      = "stacked"      // both change some inputs the same way; the merge compounds them
	KindCombined     = "combined"     // both change it differently; the merge is neither, nor their sum
)

var kindOrder = []string{KindDuplicate, KindLost, KindUnexpected, KindInterference, KindStacked, KindCombined}

// SevereKind reports whether a behaviour kind is a definite breakage.
func SevereKind(k string) bool { return k == KindDuplicate || k == KindLost || k == KindUnexpected }

func kindRank(k string) int {
	for i, x := range kindOrder {
		if x == k {
			return i
		}
	}
	return len(kindOrder)
}

// Outputs holds one probe's results per version: base, left, right, merge.
type Outputs struct {
	Base, Left, Right, Merge []string
	// Second runs of base and merge; outputs that differ between runs are
	// non-deterministic and ignored.
	BaseAgain, MergeAgain []string
}

func at(xs []string, i int) string {
	if i >= len(xs) || xs[i] == "" {
		return Absent
	}
	return xs[i]
}

// Judge checks semantic conflict-freedom on concrete inputs. The rule is the
// one SafeMerge proves statically (Sousa, Dillig & Lahiri, OOPSLA 2018),
// after Horwitz, Prins & Reps (1989): where one branch changes a result
// relative to base, the merge must agree with that branch; where neither
// does, the merge must agree with base. Inputs both branches change are
// split into duplicated work (the same change on every input either
// touches), compositions a person should confirm, and compositions that are
// plainly independent (one result wins, or the effects add up), which are
// ignored.
func Judge(where string, inputs []string, o Outputs) *Finding {
	return JudgeWith(where, inputs, o, true)
}

// JudgeWith is Judge with the composition filter optional (for ablation).
func JudgeWith(where string, inputs []string, o Outputs, compFilter bool) *Finding {
	found := map[string][]Witness{}
	total := 0
	sameEverywhere, anyBoth := true, false
	var bothSame []Witness
	for i := range inputs {
		b, l, r, m := at(o.Base, i), at(o.Left, i), at(o.Right, i), at(o.Merge, i)
		if m == Absent {
			continue
		}
		if b != at(o.BaseAgain, i) || m != at(o.MergeAgain, i) {
			continue
		}
		total++
		w := Witness{Input: inputs[i], Base: b, Left: l, Right: r, Merge: m}
		lc, rc := l != b, r != b
		if (lc || rc) && l != r {
			sameEverywhere = false
		}
		switch {
		case !lc && !rc:
			if m != b {
				w.Want = b
				found[KindUnexpected] = append(found[KindUnexpected], w)
			}
		case lc != rc:
			want := l
			if rc {
				want = r
			}
			if m != want {
				w.Want = want
				if m == b {
					found[KindLost] = append(found[KindLost], w)
				} else {
					found[KindInterference] = append(found[KindInterference], w)
				}
			}
		case l == r:
			anyBoth = true
			if m != l {
				w.Want = l
				bothSame = append(bothSame, w)
			}
		default:
			if !compFilter || (m != l && m != r && !additive(w)) {
				found[KindCombined] = append(found[KindCombined], w)
			}
		}
	}
	if len(bothSame) > 0 {
		if sameEverywhere && anyBoth {
			found[KindDuplicate] = bothSame
		} else {
			for i := range bothSame {
				bothSame[i].Want = ""
			}
			found[KindStacked] = bothSame
		}
	}
	for _, k := range kindOrder {
		ws := found[k]
		if len(ws) == 0 {
			continue
		}
		n := len(ws)
		sort.SliceStable(ws, func(i, j int) bool { return inputScore(ws[i].Input) < inputScore(ws[j].Input) })
		if len(ws) > 3 {
			ws = ws[:3]
		}
		sev := Review
		if SevereKind(k) {
			sev = Break
		}
		return &Finding{Layer: LayerBehaviour, Severity: sev, Kind: k, Where: where,
			Title: behaviourTitle(k, ws[0]), Witnesses: ws, Failing: n, Total: total}
	}
	return nil
}

func number(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

// additive reports whether the merge equals base plus both branches' deltas,
// i.e. the two changes composed independently (a discount and a shipping
// change, say). Such compositions are expected, not conflicts.
func additive(w Witness) bool {
	b, ok1 := number(w.Base)
	l, ok2 := number(w.Left)
	r, ok3 := number(w.Right)
	m, ok4 := number(w.Merge)
	if !(ok1 && ok2 && ok3 && ok4) {
		return false
	}
	return math.Abs((m-b)-((l-b)+(r-b))) < 1e-9*math.Max(1, math.Abs(b))
}

var numRe = regexp.MustCompile(`-?\d+(\.\d+)?`)

// inputScore prefers witnesses a person can check in their head: small
// numbers, short arguments, no empty strings.
func inputScore(in string) float64 {
	score := float64(len(in)) * 0.05
	for _, n := range numRe.FindAllString(in, -1) {
		v, _ := strconv.ParseFloat(n, 64)
		score += math.Log10(math.Abs(v) + 1)
		if strings.Contains(n, ".") {
			score += 0.5 // whole numbers are easier to check
		}
	}
	if strings.Contains(in, `""`) {
		score += 2
	}
	return score
}

func behaviourTitle(k string, w Witness) string {
	switch k {
	case KindDuplicate:
		return "both branches make the same change, and the merge applies it twice"
	case KindLost:
		if w.Left != w.Base {
			return "the left branch's change disappears in the merge"
		}
		return "the right branch's change disappears in the merge"
	case KindUnexpected:
		return "neither branch changes this result, but the merge does"
	case KindInterference:
		if w.Left != w.Base {
			return "the right branch changes what the left branch's new code returns"
		}
		return "the left branch changes what the right branch's new code returns"
	case KindStacked:
		return "both branches change these cases the same way and the merge compounds them; confirm that's intended"
	case KindCombined:
		return "both branches change this result, and the merge combines them in a way neither tested"
	}
	return ""
}
