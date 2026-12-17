package opds

import (
	"net/http"

	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
)

type personalFeed struct {
	path, title, description string
	filter                   library.ListBooksFilter
}

var personalFeeds = []personalFeed{
	{
		path:        "/continue",
		title:       "Continue Reading",
		description: "Books in progress, most recently read first",
		filter:      library.ListBooksFilter{Status: model.ProgressStatusReading, Sort: "progress"},
	},
	{
		path:        "/finished",
		title:       "Recently Finished",
		description: "Books you finished, newest completions first",
		filter:      library.ListBooksFilter{Status: model.ProgressStatusFinished, Sort: "finished"},
	},
	{
		path:        "/next-in-series",
		title:       "Next in Series",
		description: "The next unread book in each series you started",
		filter:      library.ListBooksFilter{NextInSeries: true, Status: model.ProgressStatusUnread, Sort: "series"},
	},
}

func (f personalFeed) id() string {
	return "urn:spine:" + f.path[1:]
}

func (f personalFeed) entry(prefixURL, updated string) atomEntry {
	return atomEntry{
		ID:      f.id(),
		Title:   f.title,
		Updated: updated,
		Content: &atomText{Type: "text", Body: f.description},
		Links:   []atomLink{{Rel: "subsection", Href: prefixURL + f.path, Type: mimeAcqFeed}},
	}
}

func (h *Handler) personalHandler(feed personalFeed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		filter := feed.filter
		filter.UserID = auth.UserFromContext(r.Context()).ID
		page, limit, offset := acquisitionPagination(r)
		filter.Limit, filter.Offset = limit, offset
		res, err := h.library.ListBooks(r.Context(), filter)
		if err != nil {
			h.log.Error("opds list personal books", "feed", feed.id(), "error", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		h.writeAcquisitionFeed(
			w,
			r,
			feed.id(),
			feed.title,
			feed.path,
			"",
			res,
			page,
			limit,
		)
	}
}
