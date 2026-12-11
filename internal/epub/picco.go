package epub

import (
	"archive/zip"
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
)

const (
	defaultPiccoMaxDim = 800
	piccoJPEGQuality   = 78
)

// OptimizeForPicco produces an e-ink/Picco-optimized copy of an EPUB at dstPath atomically.
// JPEG and PNG images are converted to 8-bit grayscale, downscaled to fit within maxDim using
// CatmullRom interpolation, and re-encoded in their original format (keeping the exact same
// entry name and extension). Every non-image entry is copied byte-for-byte identically with
// the exact same zip entry name and order.
func OptimizeForPicco(srcPath, dstPath string, maxDim int) error {
	if maxDim <= 0 {
		maxDim = defaultPiccoMaxDim
	}

	zr, err := openEPUBZip(srcPath)
	if err != nil {
		return fmt.Errorf("open source epub: %w", err)
	}
	defer zr.Close()

	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}

	tmpFile, err := os.CreateTemp(dstDir, ".spine-picco-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp epub: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	zw := zip.NewWriter(tmpFile)

	for _, f := range zr.File {
		ext := strings.ToLower(path.Ext(f.Name))
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
			// Preserve every non-image entry byte-for-byte with identical name and order.
			if err := copyZipEntry(zw, f); err != nil {
				return fmt.Errorf("copy entry %q: %w", f.Name, err)
			}
			continue
		}

		origBytes, err := readZipFile(f)
		if err != nil {
			return fmt.Errorf("read image entry %q: %w", f.Name, err)
		}

		optimized, ok := optimizeImageBytes(origBytes, ext, maxDim)
		if !ok || len(optimized) >= len(origBytes) {
			if err := zw.Copy(f); err != nil {
				return fmt.Errorf("copy original image %q: %w", f.Name, err)
			}
			continue
		}

		if err := writeDeflatedBytes(zw, f.Name, optimized, f.Modified); err != nil {
			return fmt.Errorf("write optimized image %q: %w", f.Name, err)
		}
	}

	if err := zw.Close(); err != nil {
		return fmt.Errorf("close zip writer: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync temp epub: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp epub: %w", err)
	}

	_ = zr.Close()

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("rename temp epub to destination: %w", err)
	}
	cleanupTmp = false
	return nil
}

func optimizeImageBytes(orig []byte, ext string, maxDim int) ([]byte, bool) {
	src, _, err := image.Decode(bytes.NewReader(orig))
	if err != nil {
		return nil, false
	}

	bounds := src.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, false
	}

	// Composite on white paper before scaling. Gray has no alpha channel;
	// copying premultiplied colors directly would turn transparent ink black.
	gray := image.NewGray(image.Rect(0, 0, w, h))
	draw.Draw(gray, gray.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(gray, gray.Bounds(), src, bounds.Min, draw.Over)

	outImg := gray
	if w > maxDim || h > maxDim {
		newW, newH := fitDimensions(w, h, maxDim)
		scaled := image.NewGray(image.Rect(0, 0, newW, newH))
		draw.CatmullRom.Scale(scaled, scaled.Bounds(), gray, gray.Bounds(), draw.Src, nil)
		outImg = scaled
	}

	var buf bytes.Buffer
	switch ext {
	case ".jpg", ".jpeg":
		if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: piccoJPEGQuality}); err != nil {
			return nil, false
		}
	case ".png":
		enc := &png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, outImg); err != nil {
			return nil, false
		}
	default:
		return nil, false
	}

	return buf.Bytes(), true
}

func fitDimensions(w, h, maxDim int) (int, int) {
	if w >= h {
		newW := maxDim
		newH := max(1, int(math.Round(float64(h)*float64(maxDim)/float64(w))))
		return newW, newH
	}
	newH := maxDim
	newW := max(1, int(math.Round(float64(w)*float64(maxDim)/float64(h))))
	return newW, newH
}
