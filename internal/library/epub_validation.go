package library

import (
	"archive/zip"
	"bufio"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/abs3ntdev/spine/internal/epub"
)

var ErrInvalidEPUB = errors.New("invalid EPUB")

func epubInputError(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrInvalidEPUB, err)
}

func readEPUBMetadata(src string) (*epub.Metadata, error) {
	if err := validateEPUB(src); err != nil {
		return nil, epubInputError(err)
	}
	meta, err := epub.ParseMetadata(src)
	if err != nil {
		return nil, epubInputError(err)
	}
	return meta, nil
}

// Metadata extraction and the reader tolerate missing container documents,
// unknown spine IDs and unreadable chapters. Don't publish those as books.
func validateEPUB(filename string) error {
	zr, err := zip.OpenReader(filename)
	if err != nil {
		return err
	}
	defer zr.Close()

	mime, err := zr.Open("mimetype")
	if err != nil {
		return errors.New("missing mimetype")
	}
	defer mime.Close()
	const want = "application/epub+zip"
	data, err := io.ReadAll(io.LimitReader(mime, int64(len(want)+1)))
	if err != nil || string(data) != want {
		return errors.New("incorrect mimetype")
	}

	var container struct {
		XMLName xml.Name `xml:"container"`
		Roots   []struct {
			Path string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if err := readEPUBXML(zr, "META-INF/container.xml", &container); err != nil {
		return err
	}
	if len(container.Roots) == 0 {
		return errors.New("missing package document")
	}
	opf := container.Roots[0].Path
	var pkg struct {
		XMLName xml.Name `xml:"package"`
		Items   []struct {
			ID   string `xml:"id,attr"`
			Href string `xml:"href,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			ID string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
	}
	if err := readEPUBXML(zr, opf, &pkg); err != nil {
		return err
	}
	if len(pkg.Spine) == 0 {
		return errors.New("empty spine")
	}
	items := make(map[string]string, len(pkg.Items))
	for _, item := range pkg.Items {
		if _, exists := items[item.ID]; item.ID == "" || exists {
			return errors.New("missing or duplicate manifest ID")
		}
		items[item.ID] = item.Href
	}
	checked := make(map[string]bool)
	for _, ref := range pkg.Spine {
		u, err := url.Parse(items[ref.ID])
		if err != nil || u.Path == "" || u.Host != "" || u.IsAbs() {
			return errors.New("invalid spine reference")
		}
		chapter := path.Join(path.Dir(opf), u.Path)
		if checked[chapter] {
			continue
		}
		var doc struct{ XMLName xml.Name }
		if err := readEPUBXML(zr, chapter, &doc); err != nil {
			return err
		}
		if doc.XMLName.Local != "html" && doc.XMLName.Local != "svg" {
			return fmt.Errorf("invalid spine document %q", chapter)
		}
		checked[chapter] = true
	}
	return nil
}

func readEPUBXML(archive fs.FS, name string, target any) error {
	f, err := archive.Open(name)
	if err != nil {
		return fmt.Errorf("missing EPUB entry %q", name)
	}
	defer f.Close()
	r := bufio.NewReader(f)
	prefix, err := r.Peek(2)
	if err != nil {
		return fmt.Errorf("read EPUB entry %q: %w", name, err)
	}
	utf16 := epub.UTF16Decoder(prefix)
	if utf16 != nil {
		r = bufio.NewReader(utf16.Reader(r))
	}
	dec := xml.NewDecoder(r)
	if utf16 != nil {
		// The XML declaration still names the original encoding. Don't decode twice.
		dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
			switch strings.ToUpper(charset) {
			case "UTF-16", "UTF-16LE", "UTF-16BE":
				return input, nil
			}
			return nil, fmt.Errorf("unexpected encoding %q in UTF-16 document", charset)
		}
	}
	dec.Entity = xml.HTMLEntity
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("decode EPUB entry %q: %w", name, err)
	}
	// Read to EOF so archive/zip checks the entry's CRC.
	_, err = io.Copy(io.Discard, r)
	return err
}
