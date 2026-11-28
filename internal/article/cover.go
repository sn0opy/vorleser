package article

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"

	_ "image/gif"
	_ "image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxCoverDownload = 10 << 20
	coverMaxSide     = 300
	coverQuality     = 80
	maxCoverPixels   = 40_000_000
)

func (f *Fetcher) FetchCover(ctx context.Context, imageURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", f.userAgent)
	req.Header.Set("Accept", "image/jpeg,image/png,image/webp,image/gif;q=0.8")

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cover download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cover download failed: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverDownload+1))
	if err != nil {
		return nil, fmt.Errorf("cover download failed: %w", err)
	}
	if len(raw) > maxCoverDownload {
		return nil, fmt.Errorf("cover image larger than %d MB", maxCoverDownload>>20)
	}
	return MakeCover(raw)
}

func MakeCover(raw []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("cover: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxCoverPixels {
		return nil, fmt.Errorf("cover: unsupported image size %dx%d", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("cover: %w", err)
	}

	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > coverMaxSide || h > coverMaxSide {
		if w >= h {
			w, h = coverMaxSide, max(1, h*coverMaxSide/w)
		} else {
			w, h = max(1, w*coverMaxSide/h), coverMaxSide
		}
	}
	// white background, so transparent PNGs don't turn black
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: coverQuality}); err != nil {
		return nil, fmt.Errorf("cover: %w", err)
	}
	return out.Bytes(), nil
}
