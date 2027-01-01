package optimize_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/tollwerk/lean-media/internal/analyze"
	"github.com/tollwerk/lean-media/internal/report"
	"github.com/tollwerk/lean-media/internal/run"
	"github.com/tollwerk/lean-media/internal/run/runtest"
)

// TestAVIFIsRefinedAtTheThoroughSpeed covers the last steps of the search: the fast speed reaches the
// target of 60 at q60 with 50 bytes per step.
func TestAVIFIsRefinedAtTheThoroughSpeed(t *testing.T) {
	for name, c := range map[string]struct {
		setting string
		shift   int
		perStep int
		bytes   int64
		broken  bool
	}{
		"better score, lower setting":   {shift: 3, perStep: 40, setting: "q57", bytes: 2280},
		"same score, same setting":      {shift: 0, perStep: 40, setting: "q60", bytes: 2400},
		"worse score, higher setting":   {shift: -2, perStep: 40, setting: "q62", bytes: 2480},
		"never reached, fast one stays": {shift: -50, perStep: 40, setting: "q60", bytes: 3000},
		"larger file, fast one stays":   {shift: 0, perStep: 70, setting: "q60", bytes: 3000},
		"failing tool, fast one stays":  {broken: true, setting: "q60", bytes: 3000},
	} {
		t.Run(name, func(t *testing.T) {
			s := newToolbox(800, 600).script()
			s.On("avifenc", func(a []string) (run.Result, error) {
				q, err := strconv.Atoi(a[1])
				if err != nil {
					return run.Result{}, err
				}
				perStep := 50
				if contains(a, "3") {
					if c.broken {
						return runtest.Fail(1, "out of memory")(a)
					}
					perStep = c.perStep
				}

				return run.Result{}, os.WriteFile(a[len(a)-1], make([]byte, q*perStep), 0o600)
			})
			s.On("ssimulacra2", func(a []string) (run.Result, error) {
				m := setting.FindStringSubmatch(a[1])
				score, err := strconv.Atoi(m[1])
				if err != nil {
					return run.Result{}, err
				}
				if strings.Contains(a[1], "thorough") {
					score += c.shift
				}

				return run.Result{Stdout: []byte(strconv.Itoa(score) + ".0\n")}, nil
			})
			r := read(t, `{"target":60,"formats":["avif"],"preview":false}`)
			result, err := optimizer(t, s).Optimize(context.Background(), medium(t, report.KindPhoto, analyze.FormatJPEG, false), r, t.TempDir())
			if err != nil || len(result.Errors) != 0 {
				t.Fatalf("err = %v, errors = %+v", err, result.Errors)
			}
			v := result.Renditions[0].Variants
			if len(v) != 1 || v[0].Setting != c.setting || v[0].Bytes != c.bytes || v[0].Score < 60 {
				t.Fatalf("variants = %+v, want %s with %d bytes", v, c.setting, c.bytes)
			}
		})
	}
}
