package bench

import (
	"path/filepath"
	"testing"

	"github.com/20041540MichaelKelly/clash"
)

// Every scenario must merge without a textual conflict and be judged
// correctly by the full method. literal-vat is left out: whether random
// inputs reach its trigger depends on the seed (the paper reports its rate).
func TestFullMethodOnClashBench(t *testing.T) {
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
			ws, err := clash.NewWorkspace(clash.Git{Dir: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer ws.Close()
			r, err := clash.NewAnalyzer(ws, clash.DefaultOptions()).AnalyzePair("left", "right")
			if err != nil {
				t.Fatal(err)
			}
			if r.Status == clash.StatusText {
				t.Fatalf("scenario has a textual conflict: %+v", r.Findings)
			}
			if s.Name == "literal-vat" {
				return
			}
			flagged := r.Status.Severe() || r.Status == clash.StatusDivergent
			if flagged != s.Conflict {
				t.Fatalf("status %s, want conflict=%v: %+v", r.Status, s.Conflict, r.Findings)
			}
			if s.Conflict && string(r.Findings[0].Layer) != s.Layer {
				t.Fatalf("found in layer %s, want %s", r.Findings[0].Layer, s.Layer)
			}
		})
	}
}
