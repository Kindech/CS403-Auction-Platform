package httpapi

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"auction/backend/internal/db"
	"auction/backend/internal/models"
	"auction/backend/internal/redisstate"
)

type createItemRequest struct {
	Title         string    `json:"title"`
	Description   string    `json:"description"`
	ImageURL      string    `json:"image_url"`  // older clients: a single photo
	ImageURLs     []string  `json:"image_urls"` // photos in display order; the first is the cover
	StartingPrice float64   `json:"starting_price"`
	BidIncrement  float64   `json:"bid_increment"`
	StartTime     time.Time `json:"start_time"`
	EndTime       time.Time `json:"end_time"`
}

func (s *Server) handleListItems(w http.ResponseWriter, r *http.Request) {
	items, err := db.ListItems(r.Context(), s.pool)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list items")
		return
	}
	s.attachLivePrices(r, items)
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleGetItem(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	item, err := db.GetItem(r.Context(), s.pool, id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "item not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get item")
		return
	}
	items := []models.Item{item}
	s.attachLivePrices(r, items)
	writeJSON(w, http.StatusOK, items[0])
}

func (s *Server) handleCreateItem(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFrom(r)
	var req createItemRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.ImageURLs = normalizeImageURLs(req.ImageURL, req.ImageURLs)
	if msg := validateItem(req, time.Now()); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	item := models.Item{
		SellerID:      claims.UserID,
		Title:         req.Title,
		Description:   req.Description,
		ImageURL:      coverImage(req.ImageURLs),
		ImageURLs:     req.ImageURLs,
		StartingPrice: req.StartingPrice,
		BidIncrement:  req.BidIncrement,
		StartTime:     req.StartTime,
		EndTime:       req.EndTime,
	}
	created, err := db.CreateItem(r.Context(), s.pool, item)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create item")
		return
	}
	_ = db.LogAudit(r.Context(), s.pool, claims.UserID, "item.create", "item", created.ID, created.Title, r.RemoteAddr)

	// If the item is immediately live, initialize its Redis state right away
	// so bids can be accepted before the worker's next lifecycle tick.
	if created.Status == models.ItemLive {
		s.initLiveState(r, created)
	}

	writeJSON(w, http.StatusCreated, created)
}

// handleUpdateItem lets a seller change their own item while it is still
// upcoming. Once it starts, bidders have seen its price and increment and
// bid-worker has loaded them into Redis, so its terms are fixed.
func (s *Server) handleUpdateItem(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFrom(r)
	var req createItemRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.ImageURLs = normalizeImageURLs(req.ImageURL, req.ImageURLs)
	now := time.Now()
	if msg := validateItem(req, now); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	// Editing must not start the auction: that happens only through
	// bid-worker's activation, which also loads the item into Redis.
	if !req.StartTime.After(now) {
		writeError(w, http.StatusBadRequest, "start_time must be in the future (only upcoming items can be edited)")
		return
	}

	id := chi.URLParam(r, "id")
	oldImages, err := db.UpdateUpcomingItem(r.Context(), s.pool, models.Item{
		ID:            id,
		SellerID:      claims.UserID,
		Title:         req.Title,
		Description:   req.Description,
		ImageURL:      coverImage(req.ImageURLs),
		ImageURLs:     req.ImageURLs,
		StartingPrice: req.StartingPrice,
		BidIncrement:  req.BidIncrement,
		StartTime:     req.StartTime,
		EndTime:       req.EndTime,
	})
	if s.writeItemWriteError(w, err, "failed to update item") {
		return
	}
	_ = db.LogAudit(r.Context(), s.pool, claims.UserID, "item.update", "item", id, req.Title, r.RemoteAddr)
	s.deleteUnusedImages(r, oldImages)

	updated, err := db.GetItem(r.Context(), s.pool, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get item")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// handleDeleteItem lets a seller delete their own upcoming or live item as
// long as nobody has bid on it. With bids, deleting would erase other
// people's bids; once ended, the auction's result stays on record either way.
func (s *Server) handleDeleteItem(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFrom(r)
	id := chi.URLParam(r, "id")

	// A live item's accepted bids reach Postgres a moment after Redis (the
	// worker writes in batches), so a leader in Redis counts as a bid too.
	if st, ok, err := redisstate.Get(r.Context(), s.redis, id); err == nil && ok && st.BidderID != "" {
		item, gerr := db.GetItem(r.Context(), s.pool, id)
		if gerr == nil && item.SellerID == claims.UserID {
			writeError(w, http.StatusConflict, "this item already has bids and can't be deleted")
			return
		}
	}

	status, images, err := db.DeleteItemWithoutBids(r.Context(), s.pool, id, claims.UserID)
	if s.writeItemWriteError(w, err, "failed to delete item") {
		return
	}
	if status == models.ItemLive {
		// New bids are refused (auction_not_live) from now on. A bid being
		// decided at this very moment can't be written either - its item is
		// gone - and is recorded as dropped, the same as TC-14.
		_ = redisstate.Delete(r.Context(), s.redis, id)
	}
	_ = db.LogAudit(r.Context(), s.pool, claims.UserID, "item.delete", "item", id, string(status), r.RemoteAddr)
	s.deleteUnusedImages(r, images)
	w.WriteHeader(http.StatusNoContent)
}

// writeItemWriteError maps the db errors of an edit/delete to a response.
// Returns true if it wrote one.
func (s *Server) writeItemWriteError(w http.ResponseWriter, err error, fallback string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, db.ErrNotFound):
		writeError(w, http.StatusNotFound, "item not found")
	case errors.Is(err, db.ErrNotOwner):
		writeError(w, http.StatusForbidden, "you can only change your own items")
	case errors.Is(err, db.ErrNotUpcoming):
		writeError(w, http.StatusConflict, "the auction has already started, so this item can't be edited")
	case errors.Is(err, db.ErrHasBids):
		writeError(w, http.StatusConflict, "this item already has bids and can't be deleted")
	case errors.Is(err, db.ErrEnded):
		writeError(w, http.StatusConflict, "the auction has ended, so this item can't be deleted")
	default:
		writeError(w, http.StatusInternalServerError, fallback)
	}
	return true
}

// deleteUnusedImages removes uploaded photos no item shows any more.
// Best effort: a leftover photo only costs storage.
func (s *Server) deleteUnusedImages(r *http.Request, urls []string) {
	if s.images == nil || len(urls) == 0 {
		return
	}
	used, err := db.ImagesInUse(r.Context(), s.pool, urls)
	if err != nil {
		return
	}
	for _, u := range urls {
		if used[u] {
			continue
		}
		if err := s.images.Delete(r.Context(), u); err != nil {
			log.Printf("images: delete %s: %v", u, err)
		}
	}
}

func (s *Server) handleMyItems(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFrom(r)
	items, err := db.ListItemsBySeller(r.Context(), s.pool, claims.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list items")
		return
	}
	s.attachLivePrices(r, items)
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleItemBids(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	bids, err := db.ListBidsForItem(r.Context(), s.pool, id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "item not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list bids")
		return
	}
	viewerID := s.optionalUserID(r)
	for i := range bids {
		bids[i].BidderKey = models.BidderKey(id, bids[i].UserID)
		if bids[i].UserID != viewerID {
			bids[i].UserName = models.MaskDisplayName(bids[i].UserName)
			bids[i].UserID = "" // a stable ID would link the masked name across items
		}
	}
	writeJSON(w, http.StatusOK, bids)
}

func (s *Server) handleMyBids(w http.ResponseWriter, r *http.Request) {
	claims, _ := claimsFrom(r)
	bids, err := db.ListBidsForUser(r.Context(), s.pool, claims.UserID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list bids")
		return
	}
	writeJSON(w, http.StatusOK, bids)
}
