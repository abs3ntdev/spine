package jobs

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/config"
)

func TestMonitorRejectsUncertainTorrentIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, pin, response string
		want                error
	}{
		{name: "ambiguous tag", response: `[{"hash":"a"},{"hash":"b"}]`, want: acquisition.ErrTorrentMismatch},
		{name: "no hash", response: `[{}]`, want: acquisition.ErrTorrentMismatch},
		{name: "wrong tag", response: `[{"hash":"a","tags":"other, tag-extra"}]`, want: acquisition.ErrTorrentMismatch},
		{name: "changed pin", pin: "a", response: `[{"hash":"b"}]`, want: acquisition.ErrTorrentMismatch},
		{name: "ambiguous hash", pin: "a", response: `[{"hash":"a"},{"hash":"b"}]`, want: acquisition.ErrTorrentMismatch},
		{name: "missing pin", pin: "a", response: `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("hashes") != tc.pin {
					t.Error("monitor fell back to tag after pinning")
				}
				fmt.Fprint(w, tc.response)
			}))
			defer server.Close()
			qbit := acquisition.NewQBitClient(config.QBittorrentConfig{URL: server.URL}, nil)
			worker := monitorDownloadWorker{deps: Deps{QBit: qbit}}
			got, err := worker.findTorrent(t.Context(), tc.pin, "tag")
			if got != nil || !errors.Is(err, tc.want) {
				t.Fatalf("got (%v, %v), want (nil, %v)", got, err, tc.want)
			}
		})
	}
}
