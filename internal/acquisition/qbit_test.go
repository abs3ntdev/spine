package acquisition

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/abs3ntdev/spine/internal/config"
)

// Serialize HTTP/1.1 in memory so net/http chooses the actual wire framing.
type qbitTransport struct {
	logins int
	adds   []*http.Request
}

func (tr *qbitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var wire bytes.Buffer
	if err := req.Write(&wire); err != nil {
		return nil, err
	}
	w := httptest.NewRecorder()
	switch req.Method + " " + req.URL.Path {
	case "POST /api/v2/auth/login":
		tr.logins++
	case "POST /api/v2/torrents/add":
		r, err := http.ReadRequest(bufio.NewReader(&wire))
		if err != nil {
			return nil, err
		}
		tr.adds = append(tr.adds, r)
		if len(tr.adds) == 1 {
			w.WriteHeader(http.StatusForbidden)
			return w.Result(), nil
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return w.Result(), nil
	}
	w.WriteString("Ok.")
	return w.Result(), nil
}

func TestQBitAddMultipart(t *testing.T) {
	newClient := func() (*QBitClient, *qbitTransport) {
		q := NewQBitClient(config.QBittorrentConfig{
			URL: "http://qbit.invalid", Username: "reader", Category: " books ",
		}, nil)
		tr := &qbitTransport{}
		q.http.SetTransport(tr)
		return q, tr
	}

	t.Run("file", func(t *testing.T) {
		q, tr := newClient()
		data := []byte("d4:info4:\x00\xff\r\ne")
		err := q.AddTorrentFile(
			t.Context(),
			" Book \"A\"\r\n.torrent ",
			data,
			" ",
			" spine-file ",
		)
		if err != nil {
			t.Fatal(err)
		}
		r := tr.checkRetry(t)
		want := map[string][]string{"category": {"books"}, "tags": {"spine-file"}}
		if !reflect.DeepEqual(r.MultipartForm.Value, want) {
			t.Error("unexpected file submission fields")
		}
		file, header, err := r.FormFile("torrents")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		got, err := io.ReadAll(file)
		if err != nil || !bytes.Equal(got, data) {
			t.Error("torrent contents changed")
		}
		if header.Filename != `Book "A"%0D%0A.torrent` || header.Header.Get("Content-Type") != "application/x-bittorrent" {
			t.Error("unexpected torrent filename or MIME type")
		}
	})

	t.Run("URL", func(t *testing.T) {
		q, tr := newClient()
		const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Book"
		err := q.AddURL(
			t.Context(),
			" "+magnet+" ",
			" audio ",
			" spine-url ",
		)
		if err != nil {
			t.Fatal(err)
		}
		r := tr.checkRetry(t)
		want := map[string][]string{"urls": {magnet}, "category": {"audio"}, "tags": {"spine-url"}}
		if !reflect.DeepEqual(r.MultipartForm.Value, want) || len(r.MultipartForm.File) != 0 {
			t.Error("unexpected URL submission fields")
		}
	})
}

func (tr *qbitTransport) checkRetry(t *testing.T) *http.Request {
	t.Helper()
	if tr.logins != 2 || len(tr.adds) != 2 {
		t.Fatalf("expected one re-login and retry, got %d logins, %d adds", tr.logins, len(tr.adds))
	}
	first, retry := tr.adds[0], tr.adds[1]
	if !bytes.Equal(checkAddBody(t, first), checkAddBody(t, retry)) {
		t.Error("multipart body changed on auth retry")
	}
	return retry
}

func checkAddBody(t *testing.T, r *http.Request) []byte {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	validLength := r.ContentLength > 0 && r.ContentLength == int64(len(body))
	if !validLength || len(r.TransferEncoding) != 0 {
		t.Errorf("Content-Length=%d for %d bytes, Transfer-Encoding=%v",
			r.ContentLength, len(body), r.TransferEncoding)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err := r.ParseMultipartForm(1024); err != nil {
		t.Fatal(err)
	}
	return body
}
