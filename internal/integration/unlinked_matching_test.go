//go:build integration

package integration_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

func TestUnlinkedMatching(t *testing.T) {
	s := newStorageFixture(t)
	ctx := t.Context()
	authSvc := auth.NewService(s.pool, crypto.NewBox("matching-integration-test-secret"), s.cfg.Auth, nil)
	server := httptest.NewServer(api.NewServer(api.ServerParams{
		Config: s.cfg, Pool: s.pool, Auth: authSvc, Library: s.Service,
		KOSync: kosync.NewHandler(s.pool, authSvc, nil, nil),
	}).Router())
	t.Cleanup(server.Close)
	client := newCookieClient(t)
	type item = map[string]any
	setup := doJSON(t, client, "POST", server.URL+"/api/v1/auth/setup", item{
		"username": "reader", "display_name": "Reader", "password": "reader-password",
	}, nil)
	defer setup.Body.Close()
	assertStatus(t, setup, 201)
	user, err := authSvc.GetUserByUsername(ctx, "reader")
	require.NoError(t, err)
	headers := map[string]string{"x-auth-user": user.Username, "x-auth-key": auth.MD5Hex("reader-password")}
	unlinked := server.URL + "/api/v1/kosync/unlinked"
	progress := server.URL + "/syncs/progress"
	put := func(t *testing.T, payload item) {
		t.Helper()
		resp := doJSON(t, client, "PUT", progress, payload, headers)
		defer resp.Body.Close()
		assertStatus(t, resp, 200)
	}

	t.Run("suggestions", func(t *testing.T) {
		add := func(title, authors string) uuid.UUID {
			t.Helper()
			var id uuid.UUID
			err := s.pool.QueryRow(ctx, `INSERT INTO books(title,sort_title,authors_text)
				VALUES ($1,$1,$2) RETURNING id`, title, authors).Scan(&id)
			require.NoError(t, err)
			return id
		}
		add("The Crossing", "Other Writer")
		crossing := add("The Crossing", "J. M. O’Neill, Ana Díaz")
		add("Echo", "Eve")
		add("Echo!", "Eve")
		solo := add("One: Story", "Alex")
		cases := []struct {
			doc, title, authors string
			want                uuid.UUID
		}{
			{"normalized", " THE--crossing ", "j m O'NEILL & ANA  DÍAZ", crossing},
			{"noauthor", "The Crossing", "", uuid.Nil},
			{"editions", "Echo", "Eve", uuid.Nil},
			{"conflict", "One: Story", "Different", uuid.Nil},
			{"fragment", "Story", "Alex", uuid.Nil},
			{"wildcard", "%", "", uuid.Nil},
			{"unique", "One: Story", "", solo},
		}
		for _, tc := range cases {
			put(t, item{"document": tc.doc, "percentage": 0.2, "metadata": item{"title": tc.title, "authors": tc.authors}})
		}
		resp := doReq(t, client, "GET", unlinked, nil, nil)
		defer resp.Body.Close()
		assertStatus(t, resp, 200)
		var list struct{ Items []item }
		decodeJSON(t, resp.Body, &list)
		byHash := map[string]item{}
		for _, row := range list.Items {
			byHash[row["document_hash"].(string)] = row
		}
		for _, tc := range cases {
			t.Run(tc.doc, func(t *testing.T) {
				row := byHash[tc.doc]
				require.NotNil(t, row)
				if tc.want == uuid.Nil {
					require.NotContains(t, row, "suggested_book_id")
					require.NotContains(t, row, "suggested_book_title")
					return
				}
				require.Equal(t, tc.want.String(), row["suggested_book_id"])
				require.NotEmpty(t, row["suggested_book_title"])
			})
		}
	})

	const locator = "/body/DocFragment[1]/body/text().2"
	for i, tc := range []struct {
		doc, title, author, xpath string
		spine                     int
		keep                      bool
	}{
		{"alias", "", "", locator, 0, true},
		{"matching", "same--TITLE", "WRITER", locator, 0, true},
		{"wrongauthor", "Same Title", "Other", locator, 0, false},
		{"wrongtitle", "Another Book", "Writer", locator, 0, false},
		{"oldrevision", "Same Title", "Writer", locator, 0, false},
		{"missingchapter", "", "", "/body/DocFragment[9]/body/text().2", 8, false},
		{"wrongspine", "", "", locator, 7, false},
		{"truncated", "", "", "/body/DocFragment[1]/body/text().999", 0, false},
	} {
		t.Run(tc.doc, func(t *testing.T) {
			book, err := s.ImportEPUB(ctx, library.ImportParams{SourcePath: storageEPUB(t, i+1)})
			require.NoError(t, err)
			id := book.Book.ID
			pos := item{"pctQ": 420000, "spine": tc.spine, "page": 2, "pages": 5, "xpath": tc.xpath}
			payload := item{"document": tc.doc, "percentage": 0.42, "progress": tc.xpath,
				"metadata": item{"title": tc.title, "authors": tc.author}}
			if tc.doc != "truncated" {
				payload["position"] = pos
			}
			put(t, payload)
			if tc.doc == "oldrevision" {
				// The hash became known after the sideload, then the managed file changed.
				_, err := s.pool.Exec(ctx, `INSERT INTO book_hashes(kosync_hash,book_id,kind,variant,metadata_rev)
					VALUES ($1,$2,'partial_md5','standard',1)`, tc.doc, id)
				require.NoError(t, err)
				_, err = s.ReplaceBookEPUB(ctx, user.ID, id, storageEPUB(t, 20), "replacement.epub")
				require.NoError(t, err)
			}
			link := doJSON(t, client, "POST", unlinked+"/"+strings.ToUpper(tc.doc)+"/link", item{"book_id": id}, nil)
			defer link.Body.Close()
			assertStatus(t, link, 200)
			var managed string
			err = s.pool.QueryRow(ctx, `SELECT kosync_hash FROM book_hashes h JOIN books b ON b.id=h.book_id
				WHERE h.book_id=$1 AND h.kind=$2 AND h.metadata_rev=b.metadata_rev`, id, model.HashKindPartialMD5).Scan(&managed)
			require.NoError(t, err)
			get := doReq(t, client, "GET", progress+"/"+managed, nil, headers)
			defer get.Body.Close()
			assertStatus(t, get, 200)
			var got item
			decodeJSON(t, get.Body, &got)
			require.Equal(t, 0.42, got["percentage"])
			if tc.keep {
				require.Equal(t, tc.xpath, got["progress"])
				require.Equal(t, tc.xpath, got["position"].(item)["xpath"])
				return
			}
			require.Empty(t, got["progress"], got)
			require.NotContains(t, got, "position")
		})
	}
}
