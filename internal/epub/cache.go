package epub

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/maypok86/otter/v2"
)

const domCacheTTL = 30 * time.Minute

type domCacheKey struct {
	path        string
	size        int64
	modTimeUnix int64
}

// DOMCache caches parsed BookDOM instances keyed by file path, size, and modification time
// so replaced or re-baked EPUB files automatically reload.
type DOMCache struct {
	cache *otter.Cache[domCacheKey, *BookDOM]
}

// NewDOMCache creates a bounded otter/v2 cache holding up to maxBooks BookDOM entries with a 30-minute TTL.
func NewDOMCache(maxBooks int) *DOMCache {
	if maxBooks <= 0 {
		maxBooks = 32
	}
	c := otter.Must(&otter.Options[domCacheKey, *BookDOM]{
		MaximumSize:      maxBooks,
		ExpiryCalculator: otter.ExpiryAccessing[domCacheKey, *BookDOM](domCacheTTL),
	})
	return &DOMCache{cache: c}
}

// Get returns a cached *BookDOM for path, loading and caching it on miss or whenever the file's
// size or modification timestamp changes.
func (c *DOMCache) Get(path string) (*BookDOM, error) {
	if c == nil || c.cache == nil {
		return OpenBookDOM(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat epub %q: %w", path, err)
	}
	key := domCacheKey{
		path:        path,
		size:        info.Size(),
		modTimeUnix: info.ModTime().UnixNano(),
	}
	return c.cache.Get(context.Background(), key, otter.LoaderFunc[domCacheKey, *BookDOM](
		func(_ context.Context, k domCacheKey) (*BookDOM, error) {
			return OpenBookDOM(k.path)
		},
	))
}
