package article

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"net/url"
	"testing"
)

func TestMakeCoverShrinksToSmallJPEG(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1200, 630))
	r := rand.New(rand.NewPCG(1, 2))
	for i := range src.Pix {
		src.Pix[i] = uint8(r.IntN(256))
	}
	src.Set(0, 0, color.NRGBA{})
	var in bytes.Buffer
	if err := png.Encode(&in, src); err != nil {
		t.Fatal(err)
	}

	out, err := MakeCover(in.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("output is not a JPEG: %v", err)
	}
	if cfg.Width != 300 || cfg.Height != 157 {
		t.Errorf("size = %dx%d, want 300x157", cfg.Width, cfg.Height)
	}
	if len(out) > 60_000 {
		t.Errorf("cover is %d bytes, want it small", len(out))
	}
}

func TestMakeCoverKeepsSmallImagesAndRejectsJunk(t *testing.T) {
	var in bytes.Buffer
	if err := jpeg.Encode(&in, image.NewRGBA(image.Rect(0, 0, 120, 200)), nil); err != nil {
		t.Fatal(err)
	}
	out, err := MakeCover(in.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if cfg, _ := jpeg.DecodeConfig(bytes.NewReader(out)); cfg.Width != 120 || cfg.Height != 200 {
		t.Errorf("small image was resized to %dx%d", cfg.Width, cfg.Height)
	}
	if _, err := MakeCover([]byte("<svg/>")); err == nil {
		t.Error("expected an error for an unsupported format")
	}
}

func TestResolveImage(t *testing.T) {
	base := mustURL("https://example.org/news/a.html")
	for in, want := range map[string]string{
		"/img/x.jpg":              "https://example.org/img/x.jpg",
		"//cdn.example.org/y.png": "https://cdn.example.org/y.png",
		"data:image/png;base64,":  "",
		"":                        "",
	} {
		if got := resolveImage(in, base); got != want {
			t.Errorf("resolveImage(%q) = %q, want %q", in, got, want)
		}
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
