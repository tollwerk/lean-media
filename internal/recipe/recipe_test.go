package recipe_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"code.tollwerk.net/joschi-kuphal/lean-media/internal/recipe"
)

func TestDefaultHasOneCropAllFormatsAndAPreview(t *testing.T) {
	r := recipe.Default()
	if len(r.Crops) != 1 || r.Crops[0] != (recipe.Crop{Name: "default", Width: 1, Height: 1}) {
		t.Fatalf("crops = %+v", r.Crops)
	}
	for _, f := range recipe.AllFormats {
		if !r.Has(f) {
			t.Fatalf("missing format %s", f)
		}
	}
	if !r.WantsPreview() || r.Target != nil || r.Upscale {
		t.Fatalf("recipe = %+v", r)
	}
}

func TestReadNormalizesSoEqualRecipesShareAHash(t *testing.T) {
	a, err := recipe.Read(strings.NewReader(`{"widths":[1024,512,512],"formats":["webp","avif"]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := recipe.Read(strings.NewReader(`{"crops":[{"name":"default","x":0,"y":0,"width":1,"height":1}],"widths":[512,1024],"formats":["avif","webp"],"preview":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() != b.Hash() || len(a.Hash()) != 64 {
		t.Fatalf("hashes differ: %s, %s", a.Hash(), b.Hash())
	}
	if !slices.Equal(a.Widths, []int{512, 1024}) || a.Has(recipe.JXL) {
		t.Fatalf("recipe = %+v", a)
	}
	if d := recipe.Default(); d.Hash() == a.Hash() {
		t.Fatal("different recipes share a hash")
	}
}

func TestReadRejectsInvalidRecipes(t *testing.T) {
	cases := []string{
		`{"widths":[0]}`,
		`{"widths":[70000]}`,
		`{"video":-1}`,
		`{"video":70000}`,
		`{"formats":["gif"]}`,
		`{"target":0}`,
		`{"target":101}`,
		`{"crops":[{"name":"","width":1,"height":1}]}`,
		`{"crops":[{"name":"../../escaped","width":1,"height":1}]}`,
		`{"crops":[{"name":"Hero Bild","width":1,"height":1}]}`,
		`{"crops":[{"name":"a[Q=1]","width":1,"height":1}]}`,
		`{"crops":[{"name":"a","width":1,"height":1},{"name":"a","width":1,"height":1}]}`,
		`{"crops":[{"name":"a","x":0.5,"width":0.6,"height":1}]}`,
		`{"crops":[{"name":"a","width":0,"height":1}]}`,
		`{"unknown":true}`,
		`not json`,
	}
	for _, c := range cases {
		if _, err := recipe.Read(strings.NewReader(c)); !errors.Is(err, recipe.ErrInvalid) {
			t.Errorf("%s: got %v", c, err)
		}
	}
}

func TestWidthsForSkipsUpscalingUnlessAsked(t *testing.T) {
	r, err := recipe.Read(strings.NewReader(`{"widths":[300,800,1200]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.WidthsFor(1000); !slices.Equal(got, []int{300, 800, 1000}) {
		t.Fatalf("got %v", got)
	}
	if got := r.WidthsFor(800); !slices.Equal(got, []int{300, 800}) {
		t.Fatalf("got %v", got)
	}
	// A crop wider than every requested width needs no rendition in its own width
	if got := r.WidthsFor(3000); !slices.Equal(got, []int{300, 800, 1200}) {
		t.Fatalf("got %v", got)
	}
	if got := (&recipe.Recipe{}).WidthsFor(3000); !slices.Equal(got, []int{3000}) {
		t.Fatalf("without widths got %v", got)
	}
	r.Upscale = true
	if got := r.WidthsFor(1000); !slices.Equal(got, []int{300, 800, 1200}) {
		t.Fatalf("got %v", got)
	}
}

func TestPreviewCanBeSwitchedOff(t *testing.T) {
	r, err := recipe.Read(strings.NewReader(`{"preview":false,"target":85}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.WantsPreview() || *r.Target != 85 {
		t.Fatalf("recipe = %+v", r)
	}
	var empty recipe.Recipe
	if !empty.WantsPreview() {
		t.Fatal("a recipe without preview setting wants one")
	}
}

func TestMissingAndEmptyWidthsAreTheSameRecipe(t *testing.T) {
	a, err := recipe.Read(strings.NewReader(`{"preview":false}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := recipe.Read(strings.NewReader(`{"preview":false,"widths":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() != b.Hash() {
		t.Fatalf("hashes differ: %s, %s", a.Hash(), b.Hash())
	}
	// the hash of a recipe without widths stays as it was before 1.0
	if d := recipe.Default(); d.Hash() != "f7de4e2fffd7b877feb3757a14099bb5bd45e5db3b62e7f32e598e95e78b0e8e" {
		t.Fatalf("hash of the default recipe changed: %s", d.Hash())
	}
}
