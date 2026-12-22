package optimize_test

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run"
	"code.tollwerk.net/joschi-kuphal/lean-media/internal/run/runtest"
)

// toolbox imitates the tools: every encoder writes a file whose size grows
// with the setting, and ssimulacra2 scores a file by the setting in its name.
type toolbox struct {
	dims  map[string][2]int
	sizes map[string]int
	// scores of files without a setting in their name, by a part of the name
	scores map[string]float64
	// svgo is the output of svgo; empty means the preview of primitive
	svgo string
	mu   sync.Mutex
}

// previewSVG is the output of primitive, already in the form svgo leaves it.
const previewSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="768"><rect width="1024" height="768" fill="#98908f"/><g transform="scale(4)" fill-opacity=".5"><ellipse cx="1" cy="1" rx="1" ry="1"/><ellipse cx="2" cy="2" rx="1" ry="1"/></g></svg>`

var setting = regexp.MustCompile(`\.q(\d+)\.`)

func newToolbox(width, height int) *toolbox {
	return &toolbox{
		dims:   map[string][2]int{"input": {width, height}},
		sizes:  map[string]int{"cjpegli": 100, "cjxl": 70, "avifenc": 50, "cwebp": 110, "oxipng": 5000, "pngquant": 2000, "lossless-cjxl": 3000, "lossless-cwebp": 6000},
		scores: map[string]float64{"reference": 80, "palette": 95, "lossless": 100},
	}
}

func clean(path string) string {
	if i := strings.Index(path, "["); i >= 0 {
		return path[:i]
	}

	return path
}

func (b *toolbox) write(path string, n int) error {
	return os.WriteFile(clean(path), []byte(strings.Repeat("x", n)), 0o600)
}

func (b *toolbox) dim(path string) [2]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if d, ok := b.dims[clean(path)]; ok {
		return d
	}

	return b.dims["input"]
}

func (b *toolbox) setDim(path string, d [2]int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dims[clean(path)] = d
}

func (b *toolbox) script() *runtest.Script {
	s := runtest.NewScript()
	s.On("vips", func(args []string) (run.Result, error) {
		switch args[0] {
		case "thumbnail":
			d := b.dim(args[1])
			if w, err := strconv.Atoi(args[3]); err == nil && w < 10000000 && (w < d[0] || !contains(args, "down")) {
				d = [2]int{w, d[1] * w / d[0]}
			}
			b.setDim(args[2], d)
		case "crop":
			w, _ := strconv.Atoi(args[5])
			h, _ := strconv.Atoi(args[6])
			b.setDim(args[2], [2]int{w, h})
		}

		return run.Result{}, b.write(args[2], 1000)
	})
	s.On("vipsheader", func(args []string) (run.Result, error) {
		d := b.dim(args[2])
		if args[1] == "width" {
			return run.Result{Stdout: []byte(strconv.Itoa(d[0]) + "\n")}, nil
		}

		return run.Result{Stdout: []byte(strconv.Itoa(d[1]) + "\n")}, nil
	})
	encoder := func(tool string, out func([]string) string) runtest.Handler {
		return func(args []string) (run.Result, error) {
			path := out(args)
			n := 0
			if m := setting.FindStringSubmatch(path); m != nil {
				q, _ := strconv.Atoi(m[1])
				n = q * b.sizes[tool]
			} else {
				n = b.sizes["lossless-"+tool]
			}

			return run.Result{}, b.write(path, n)
		}
	}
	s.On("cjpegli", encoder("cjpegli", func(a []string) string { return a[1] }))
	s.On("cjxl", encoder("cjxl", func(a []string) string { return a[1] }))
	s.On("avifenc", encoder("avifenc", func(a []string) string { return a[len(a)-1] }))
	s.On("cwebp", encoder("cwebp", func(a []string) string { return a[len(a)-1] }))
	s.On("oxipng", func(a []string) (run.Result, error) {
		if strings.Contains(a[len(a)-1], "pngquant") {
			return run.Result{}, b.write(a[5], b.sizes["pngquant"]*3/4)
		}

		return run.Result{}, b.write(a[5], b.sizes["oxipng"])
	})
	s.On("pngquant", func(a []string) (run.Result, error) { return run.Result{}, b.write(a[5], b.sizes["pngquant"]) })
	decode := func(in, out int) runtest.Handler {
		return func(a []string) (run.Result, error) { return run.Result{}, b.write(a[out], len(a[in])) }
	}
	s.On("avifdec", func(a []string) (run.Result, error) {
		if a[0] == "--depth" {
			a = a[2:]
		}

		return run.Result{}, b.write(a[1], len(a[0]))
	})
	s.On("djxl", decode(0, 1))
	s.On("dwebp", decode(1, 3))
	s.On("ssimulacra2", func(a []string) (run.Result, error) {
		if m := setting.FindStringSubmatch(a[1]); m != nil {
			return run.Result{Stdout: []byte(m[1] + ".00000000\n")}, nil
		}
		for part, score := range b.scores {
			if strings.Contains(a[1], part) {
				return run.Result{Stdout: []byte(fmt.Sprintf("%.8f\n", score))}, nil
			}
		}

		return run.Result{Stdout: []byte("100.0\n")}, nil
	})
	s.On("primitive", func(a []string) (run.Result, error) {
		return run.Result{}, os.WriteFile(a[3], []byte(previewSVG), 0o600)
	})
	// svgo writes the minified preview, or for a vector graphic the minified input
	s.On("svgo", func(a []string) (run.Result, error) {
		out := previewSVG
		if b.svgo != "" {
			out = b.svgo
		}

		return run.Result{}, os.WriteFile(a[5], []byte(out), 0o600)
	})

	return s
}

func contains(args []string, value string) bool {
	for _, a := range args {
		if a == value {
			return true
		}
	}

	return false
}
