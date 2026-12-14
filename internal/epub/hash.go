package epub

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	partialMD5Step = 1024
	partialMD5Size = 1024
	// KOReader limits names to 120 runes and spine.koplugin trims at 180 bytes.
	maxBaseRunes = 120 - len(".epub")
	maxBaseBytes = 180 - len(".epub")
)

// PartialMD5 computes the exact KOReader/CrossPoint partial MD5 hash of a file.
// It samples up to 1024 bytes at offsets 0 (i=-1) and 1024<<(2*i) for i in 0..10.
func PartialMD5(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open file for partial md5: %w", err)
	}
	defer f.Close()

	h := md5.New()
	buf := make([]byte, partialMD5Size)

	for i := -1; i <= 10; i++ {
		var offset int64
		if i >= 0 {
			offset = int64(partialMD5Step) << (2 * uint(i))
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return "", fmt.Errorf("seek offset %d: %w", offset, err)
		}

		n, err := io.ReadFull(f, buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return "", fmt.Errorf("read offset %d: %w", offset, err)
		}
		if n == 0 {
			break
		}
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// FilenameMD5 returns the lowercase hex MD5 of filepath.Base(filename).
func FilenameMD5(filename string) string {
	sum := md5.Sum([]byte(filepath.Base(filename)))
	return hex.EncodeToString(sum[:])
}

// FileSHA256 computes the lowercase hex SHA-256 digest of a file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open file for sha256: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash file: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SanitizeFilename produces a FAT32-safe EPUB filename:
// "<Authors> - <Title>.epub" (or "<Title>.epub" when authorsText is empty).
func SanitizeFilename(authorsText, title string) string {
	authors := cleanFilenamePart(authorsText)
	cleanTitle := cleanFilenamePart(trimEPUBSuffix(strings.TrimSpace(title)))

	var base string
	switch {
	case authors != "" && cleanTitle != "":
		base = authors + " - " + cleanTitle
	case cleanTitle != "":
		base = cleanTitle
	case authors != "":
		base = authors
	default:
		base = "book"
	}

	base = trimDotsAndSpaces(base)
	if base == "" {
		base = "book"
	}

	base = truncateStem(base, maxBaseRunes, maxBaseBytes)
	if isFAT32ReservedName(base) {
		base += "_"
	}

	return base + ".epub"
}

func trimEPUBSuffix(name string) string {
	if i := len(name) - len(".epub"); i >= 0 && strings.EqualFold(name[i:], ".epub") {
		return name[:i]
	}
	return name
}

// PiccoFilename returns the nth download candidate for a sanitized EPUB name.
// CrossPoint strips .epub, sanitizes at most 100 bytes, then restores .epub.
func PiccoFilename(name string, n int) string {
	const maxStem = 100
	base := trimEPUBSuffix(name)
	if trimDotsAndSpaces(base) == "" {
		base = "book"
	}
	var suffix string
	if len(base) > maxStem {
		// Include the entire managed name, even a collision number past byte 100.
		digest := sha256.Sum256([]byte(name))
		suffix = " - " + hex.EncodeToString(digest[:6])
	}
	if n > 1 {
		suffix += " (" + strconv.Itoa(n) + ")"
	}
	base = truncateStem(base, maxBaseRunes, maxStem-len(suffix))
	return base + suffix + ".epub"
}

// NumberedFilename adds a collision suffix to a sanitized EPUB name.
func NumberedFilename(name string, n int) string {
	suffix := " (" + strconv.Itoa(n) + ")"
	base := truncateStem(strings.TrimSuffix(name, ".epub"), maxBaseRunes-len(suffix), maxBaseBytes-len(suffix))
	return base + suffix + ".epub"
}

func truncateStem(base string, runeLimit, byteLimit int) string {
	var runes int
	for i, r := range base {
		if runes == runeLimit || i+utf8.RuneLen(r) > byteLimit {
			return trimDotsAndSpaces(base[:i])
		}
		runes++
	}
	return base
}

func cleanFilenamePart(s string) string {
	var b strings.Builder
	b.Grow(len(s))

	lastSpace := false
	for _, r := range s {
		if unicode.IsControl(r) || isInvalidFAT32Char(r) || unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}

	return trimDotsAndSpaces(b.String())
}

func isInvalidFAT32Char(r rune) bool {
	switch r {
	case ':', '?', '*', '"', '<', '>', '|', '/', '\\':
		return true
	default:
		return false
	}
}

func trimDotsAndSpaces(s string) string {
	return strings.Trim(s, ". \t\r\n")
}

func isFAT32ReservedName(name string) bool {
	upper := strings.ToUpper(name)
	switch upper {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}
