package acquisition

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/abs3ntdev/spine/internal/model"
	"github.com/nwaples/rardecode/v2"
)

const maxExtractFileBytes = 256 << 20 // 256 MiB per extracted ebook file

var ErrZipSlip = errors.New("zip entry escapes target extraction directory")

// DiscoverEPUBs inspects a completed download path (single EPUB, single ZIP/RAR, or directory)
// and returns discovered ebook candidates. EPUBs (including .kepub.epub) are preferred;
// if none are found, other ebook formats (.azw3, .mobi, .pdf) are returned so the caller
// can surface them in needs_review.
func DiscoverEPUBs(localPath, extractTempDir string) ([]model.CandidateFile, error) {
	info, err := os.Stat(localPath)
	if err != nil {
		return nil, fmt.Errorf("stat download path %q: %w", localPath, err)
	}

	if !info.IsDir() {
		name := filepath.Base(localPath)
		if format, isEPUB := classifyEbookFilename(name); isEPUB {
			return []model.CandidateFile{{
				Path:      localPath,
				Name:      name,
				SizeBytes: info.Size(),
				Format:    format,
			}}, nil
		}

		if strings.EqualFold(filepath.Ext(name), ".zip") {
			epubs, others, err := extractEbooksFromZip(localPath, extractTempDir)
			if err != nil {
				return nil, err
			}
			if len(epubs) > 0 {
				sortCandidates(epubs)
				return epubs, nil
			}
			sortCandidates(others)
			return others, nil
		}

		if strings.EqualFold(filepath.Ext(name), ".rar") {
			epubs, others, err := extractEbooksFromRAR(localPath, extractTempDir)
			if err != nil {
				return nil, err
			}
			if len(epubs) > 0 {
				sortCandidates(epubs)
				return epubs, nil
			}
			sortCandidates(others)
			return others, nil
		}

		if format, _ := classifyEbookFilename(name); format != "" {
			return []model.CandidateFile{{
				Path:      localPath,
				Name:      name,
				SizeBytes: info.Size(),
				Format:    format,
			}}, nil
		}
		return nil, nil
	}

	var (
		epubs    []model.CandidateFile
		others   []model.CandidateFile
		zipIndex int
		rarIndex int
	)

	err = filepath.WalkDir(localPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if strings.EqualFold(d.Name(), "__MACOSX") {
				return filepath.SkipDir
			}
			return nil
		}

		name := d.Name()
		if strings.HasPrefix(name, "._") {
			return nil
		}

		if format, isEPUB := classifyEbookFilename(name); format != "" {
			fi, err := d.Info()
			if err != nil {
				return fmt.Errorf("stat %q: %w", p, err)
			}
			cand := model.CandidateFile{
				Path:      p,
				Name:      name,
				SizeBytes: fi.Size(),
				Format:    format,
			}
			if isEPUB {
				epubs = append(epubs, cand)
			} else {
				others = append(others, cand)
			}
			return nil
		}

		if strings.EqualFold(filepath.Ext(name), ".zip") {
			zipIndex++
			subDest := extractTempDir
			if subDest != "" {
				subDest = filepath.Join(extractTempDir, fmt.Sprintf("zip-%03d", zipIndex))
			}
			zEpubs, zOthers, err := extractEbooksFromZip(p, subDest)
			if err != nil {
				return err
			}
			epubs = append(epubs, zEpubs...)
			others = append(others, zOthers...)
		} else if strings.EqualFold(filepath.Ext(name), ".rar") {
			rarIndex++
			subDest := extractTempDir
			if subDest != "" {
				subDest = filepath.Join(extractTempDir, fmt.Sprintf("rar-%03d", rarIndex))
			}
			rEpubs, rOthers, err := extractEbooksFromRAR(p, subDest)
			if err != nil {
				return err
			}
			epubs = append(epubs, rEpubs...)
			others = append(others, rOthers...)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk download directory %q: %w", localPath, err)
	}

	if len(epubs) > 0 {
		sortCandidates(epubs)
		return epubs, nil
	}
	sortCandidates(others)
	return others, nil
}

// SupportedEPUB checks both the discovery record and the actual path suffix.
func SupportedEPUB(candidate model.CandidateFile) bool {
	_, supported := classifyEbookFilename(filepath.Base(candidate.Path))
	return supported && (candidate.Format == "epub" || candidate.Format == "kepub")
}

func classifyEbookFilename(name string) (format string, isEPUB bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.HasSuffix(lower, ".kepub.epub"):
		return "kepub", true
	case strings.HasSuffix(lower, ".epub"):
		return "epub", true
	case strings.HasSuffix(lower, ".azw3"):
		return "azw3", false
	case strings.HasSuffix(lower, ".mobi"):
		return "mobi", false
	case strings.HasSuffix(lower, ".pdf"):
		return "pdf", false
	default:
		return "", false
	}
}

func extractEbooksFromZip(zipPath, destDir string) (epubs []model.CandidateFile, others []model.CandidateFile, err error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, nil, fmt.Errorf("open zip %q: %w", zipPath, err)
	}
	defer zr.Close()

	if strings.TrimSpace(destDir) == "" {
		return nil, nil, errors.New("extractTempDir is required to extract zip archives")
	}
	cleanDest, err := filepath.Abs(destDir)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve extract dir: %w", err)
	}

	// First pass: validate EVERY zip entry path for Zip Slip before writing anything to disk.
	type extractJob struct {
		file     *zip.File
		destPath string
		format   string
		isEPUB   bool
	}
	var epubJobs []extractJob
	var otherJobs []extractJob

	for _, f := range zr.File {
		destPath, err := validateZipEntryPath(cleanDest, f.Name)
		if err != nil {
			return nil, nil, err
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		if isIgnoredArchiveEntry(f.Name) {
			continue
		}

		base := filepath.Base(destPath)
		format, isEPUB := classifyEbookFilename(base)
		if format == "" {
			continue
		}
		job := extractJob{
			file:     f,
			destPath: destPath,
			format:   format,
			isEPUB:   isEPUB,
		}
		if isEPUB {
			epubJobs = append(epubJobs, job)
		} else {
			otherJobs = append(otherJobs, job)
		}
	}

	// Only extract other formats if the archive had no EPUBs.
	jobs := epubJobs
	extractingEPUBs := true
	if len(jobs) == 0 {
		jobs = otherJobs
		extractingEPUBs = false
	}
	if len(jobs) == 0 {
		return nil, nil, nil
	}

	if err := os.MkdirAll(cleanDest, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create extract dir: %w", err)
	}

	for _, job := range jobs {
		size, err := writeZipEntryToDisk(job.file, job.destPath)
		if err != nil {
			return nil, nil, err
		}
		cand := model.CandidateFile{
			Path:      job.destPath,
			Name:      filepath.Base(job.destPath),
			SizeBytes: size,
			Format:    job.format,
		}
		if extractingEPUBs {
			epubs = append(epubs, cand)
		} else {
			others = append(others, cand)
		}
	}

	return epubs, others, nil
}

func extractEbooksFromRAR(rarPath, destDir string) (epubs []model.CandidateFile, others []model.CandidateFile, err error) {
	if strings.TrimSpace(destDir) == "" {
		return nil, nil, errors.New("extractTempDir is required to extract rar archives")
	}
	cleanDest, err := filepath.Abs(destDir)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve extract dir: %w", err)
	}

	// Pass 1: validate every entry path against directory traversal before writing anything to disk,
	// and determine whether the archive contains any EPUBs.
	rrScan, err := rardecode.OpenReader(rarPath)
	if err != nil {
		return nil, nil, fmt.Errorf("open rar %q: %w", rarPath, err)
	}
	var hasEPUB, hasOther bool
	for {
		hdr, nextErr := rrScan.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			_ = rrScan.Close()
			return nil, nil, fmt.Errorf("read rar %q: %w", rarPath, nextErr)
		}

		destPath, valErr := validateZipEntryPath(cleanDest, hdr.Name)
		if valErr != nil {
			_ = rrScan.Close()
			return nil, nil, valErr
		}
		if hdr.IsDir || strings.HasSuffix(hdr.Name, "/") || isIgnoredArchiveEntry(hdr.Name) {
			continue
		}

		format, isEPUB := classifyEbookFilename(filepath.Base(destPath))
		if format == "" {
			continue
		}
		if isEPUB {
			hasEPUB = true
		} else {
			hasOther = true
		}
	}
	if err := rrScan.Close(); err != nil {
		return nil, nil, fmt.Errorf("close rar %q: %w", rarPath, err)
	}

	if !hasEPUB && !hasOther {
		return nil, nil, nil
	}

	if err := os.MkdirAll(cleanDest, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create extract dir: %w", err)
	}

	// Pass 2: extract matching candidates (EPUBs only when present, otherwise other ebook formats).
	rr, err := rardecode.OpenReader(rarPath)
	if err != nil {
		return nil, nil, fmt.Errorf("reopen rar %q: %w", rarPath, err)
	}
	defer rr.Close()

	for {
		hdr, nextErr := rr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return nil, nil, fmt.Errorf("read rar %q: %w", rarPath, nextErr)
		}

		destPath, valErr := validateZipEntryPath(cleanDest, hdr.Name)
		if valErr != nil {
			return nil, nil, valErr
		}
		if hdr.IsDir || strings.HasSuffix(hdr.Name, "/") || isIgnoredArchiveEntry(hdr.Name) {
			continue
		}

		format, isEPUB := classifyEbookFilename(filepath.Base(destPath))
		if format == "" {
			continue
		}
		if hasEPUB && !isEPUB {
			continue
		}

		size, writeErr := writeReaderToDisk(rr, hdr.Name, destPath)
		if writeErr != nil {
			return nil, nil, writeErr
		}
		cand := model.CandidateFile{
			Path:      destPath,
			Name:      filepath.Base(destPath),
			SizeBytes: size,
			Format:    format,
		}
		if isEPUB {
			epubs = append(epubs, cand)
		} else {
			others = append(others, cand)
		}
	}

	return epubs, others, nil
}

func validateZipEntryPath(cleanDestRoot, entryName string) (string, error) {
	if entryName == "" {
		return "", fmt.Errorf("%w: empty entry name", ErrZipSlip)
	}
	normalized := strings.ReplaceAll(entryName, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("%w: absolute path %q", ErrZipSlip, entryName)
	}
	// Reject Windows drive-letter prefixes like "C:/..." or "C:foo".
	if len(normalized) >= 2 && ((normalized[0] >= 'A' && normalized[0] <= 'Z') || (normalized[0] >= 'a' && normalized[0] <= 'z')) && normalized[1] == ':' {
		return "", fmt.Errorf("%w: drive-prefixed path %q", ErrZipSlip, entryName)
	}

	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: path traversal in %q", ErrZipSlip, entryName)
		}
	}

	joined := filepath.Join(cleanDestRoot, filepath.FromSlash(normalized))
	rel, err := filepath.Rel(cleanDestRoot, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %q resolves outside destination", ErrZipSlip, entryName)
	}

	return joined, nil
}

func isIgnoredArchiveEntry(entryName string) bool {
	normalized := strings.ReplaceAll(entryName, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if strings.EqualFold(seg, "__MACOSX") {
			return true
		}
	}
	base := filepath.Base(filepath.FromSlash(normalized))
	return strings.HasPrefix(base, "._")
}

func writeZipEntryToDisk(f *zip.File, destPath string) (int64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("open zip entry %q: %w", f.Name, err)
	}
	defer rc.Close()

	return writeReaderToDisk(rc, f.Name, destPath)
}

func writeReaderToDisk(rc io.Reader, entryName, destPath string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return 0, fmt.Errorf("create parent dir for %q: %w", destPath, err)
	}

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("create extracted file %q: %w", destPath, err)
	}

	written, copyErr := io.Copy(out, io.LimitReader(rc, maxExtractFileBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(destPath)
		return 0, fmt.Errorf("extract archive entry %q: %w", entryName, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(destPath)
		return 0, fmt.Errorf("close extracted file %q: %w", destPath, closeErr)
	}
	if written > maxExtractFileBytes {
		_ = os.Remove(destPath)
		return 0, fmt.Errorf("archive entry %q exceeds maximum extracted size (%d bytes)", entryName, maxExtractFileBytes)
	}

	return written, nil
}

func sortCandidates(cands []model.CandidateFile) {
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].Name != cands[j].Name {
			return cands[i].Name < cands[j].Name
		}
		return cands[i].Path < cands[j].Path
	})
}
