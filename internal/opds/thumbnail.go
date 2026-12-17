package opds

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/maypok86/otter/v2"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	thumbnailMIME = "image/jpeg"
	thumbnailEdge = 192
	maxCoverBytes = 20 << 20
	maxCoverEdge  = 8192
	maxCoverArea  = 12_000_000
)

var errInvalidCover = errors.New("invalid or oversized cover")

// Managed cover updates allocate a new path. Include stat data for in-place
// replacements too. Never key the cache by the token-bearing request URL.
type thumbnailKey struct {
	path     string
	modified time.Time
	size     int64
}

type thumbnailCache struct {
	images *otter.Cache[thumbnailKey, []byte]
	slots  chan struct{}
}

func newThumbnailCache() *thumbnailCache {
	return &thumbnailCache{
		images: otter.Must(&otter.Options[thumbnailKey, []byte]{
			MaximumSize:      512,
			ExpiryCalculator: otter.ExpiryAccessing[thumbnailKey, []byte](time.Hour),
		}),
		slots: make(chan struct{}, 2),
	}
}

func (h *Handler) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	path := h.coverPath(w, r)
	if path == "" {
		return
	}
	data, err := h.thumbnails.get(r.Context(), path)
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, errInvalidCover):
		http.Error(w, "Thumbnail Not Found", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Content-Type", thumbnailMIME)
	_, _ = w.Write(data)
}

func (c *thumbnailCache) get(ctx context.Context, path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCoverBytes {
		return nil, errInvalidCover
	}
	key := thumbnailKey{path: path, modified: info.ModTime(), size: info.Size()}
	return c.images.Get(ctx, key, otter.LoaderFunc[thumbnailKey, []byte](c.load))
}

func (c *thumbnailCache) load(ctx context.Context, key thumbnailKey) ([]byte, error) {
	// Otter coalesces misses for one cover. Bound simultaneous decodes of
	// distinct covers when a client fetches an entire page at once.
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	f, err := os.Open(key.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	config, _, err := image.DecodeConfig(io.LimitReader(f, key.size))
	if err != nil {
		return nil, errInvalidCover
	}
	w, h := config.Width, config.Height
	if min(w, h) <= 0 || max(w, h) > maxCoverEdge {
		return nil, errInvalidCover
	}
	if w*h > maxCoverArea {
		return nil, errInvalidCover
	}
	src, _, err := image.Decode(io.NewSectionReader(f, 0, key.size))
	if err != nil {
		return nil, errInvalidCover
	}
	if edge := max(w, h); edge > thumbnailEdge {
		w = max(1, w*thumbnailEdge/edge)
		h = max(1, h*thumbnailEdge/edge)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.BiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
