package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// =============================================================================
// SAVED LISTS HANDLERS
// =============================================================================

const (
	// savedListMaxItems caps the items one create or merge request may send
	// (handleListRestore uses the same 500).
	savedListMaxItems = 500
	// savedListMaxNameLen caps a saved list's name and each item name, in bytes.
	savedListMaxNameLen = 200
)

// handleSavedLists routes requests under /api/saved-lists:
//
//	GET    /api/saved-lists          → list all saved lists
//	POST   /api/saved-lists          → save current unchecked items as a new saved list
//	PUT    /api/saved-lists/{id}     → update saved list items from current unchecked items
//	DELETE /api/saved-lists/{id}     → delete a saved list
//	POST   /api/saved-lists/{id}/load → load saved list items into active list
func (s *Server) handleSavedLists(w http.ResponseWriter, r *http.Request) {
	tail := strings.TrimPrefix(r.URL.Path, "/api/saved-lists")
	tail = strings.Trim(tail, "/")

	if tail == "" {
		switch r.Method {
		case http.MethodGet:
			s.handleSavedListsGet(w, r)
		case http.MethodPost:
			s.handleSavedListsCreate(w, r)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		}
		return
	}

	parts := strings.Split(tail, "/")
	// saved_lists.id is a 32-bit integer; a larger id is malformed, not a database error.
	id64, err := strconv.ParseInt(parts[0], 10, 32)
	if err != nil {
		writeBadRequest(w, "Invalid ID")
		return
	}
	id := int(id64)

	if len(parts) == 2 && parts[1] == "load" && r.Method == http.MethodPost {
		s.handleSavedListLoad(w, r, id)
		return
	}

	if len(parts) == 2 && parts[1] == "merge" && r.Method == http.MethodPost {
		s.handleSavedListMerge(w, r, id)
		return
	}

	if len(parts) == 2 && parts[1] == "share" && r.Method == http.MethodPost {
		s.handleSavedListShare(w, r, id)
		return
	}

	if len(parts) == 1 && r.Method == http.MethodPut {
		s.handleSavedListUpdate(w, r, id)
		return
	}

	if len(parts) == 1 && r.Method == http.MethodDelete {
		s.handleSavedListDelete(w, r, id)
		return
	}

	writeNotFound(w, "Not found")
}

// handleSavedListsGet handles GET /api/saved-lists
func (s *Server) handleSavedListsGet(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)

	// Optional store filter: GET /api/saved-lists?store=Costco
	storeFilter := strings.TrimSpace(r.URL.Query().Get("store"))
	query := "SELECT sl.id, sl.name, COUNT(sli.id), sl.created_at, COALESCE(sl.store_name,''), COALESCE(sl.is_master,0) FROM saved_lists sl LEFT JOIN saved_list_items sli ON sli.saved_list_id = sl.id WHERE sl." + whereClause
	if storeFilter != "" {
		query += " AND LOWER(sl.store_name) = LOWER(?)"
		whereArgs = append(whereArgs, storeFilter)
	}
	query += " GROUP BY sl.id ORDER BY sl.created_at DESC"

	rows, err := s.db.Query(query, whereArgs...)
	if err != nil {
		dbError(w, err, "We couldn't load your saved lists. Please try again.")
		return
	}
	defer rows.Close()

	type savedListRow struct {
		ID        int    `json:"id"`
		Name      string `json:"name"`
		ItemCount int    `json:"item_count"`
		CreatedAt string `json:"created_at"`
		StoreName string `json:"store_name,omitempty"`
		IsMaster  bool   `json:"is_master,omitempty"`
	}

	lists := []savedListRow{}
	for rows.Next() {
		var sl savedListRow
		var isMaster int
		if err := rows.Scan(&sl.ID, &sl.Name, &sl.ItemCount, &sl.CreatedAt, &sl.StoreName, &isMaster); err != nil {
			log.Printf("Error scanning saved list row: %v", err)
			continue
		}
		sl.IsMaster = isMaster == 1
		lists = append(lists, sl)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[saved-lists] row iteration error: %v", err)
	}

	writeJSON(w, http.StatusOK, lists)
}

// handleSavedListsCreate handles POST /api/saved-lists
// Saves items as a new saved list. If "items" is provided in the body,
// uses those; otherwise saves the current active list items.
func (s *Server) handleSavedListsCreate(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	var req SavedListCreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeBadRequest(w, "Name is required")
		return
	}
	if len(req.Name) > savedListMaxNameLen {
		writeBadRequest(w, "Name is too long")
		return
	}
	if len(req.Items) > savedListMaxItems {
		writeBadRequest(w, "Too many items.")
		return
	}

	var itemsToSave []itemData
	if len(req.Items) > 0 {
		// Use provided items
		for _, item := range req.Items {
			if item.Name == "" || len(item.Name) > savedListMaxNameLen {
				continue
			}
			qty := item.Quantity
			if qty < 1 {
				qty = 1
			}
			itemsToSave = append(itemsToSave, itemData{
				Name: item.Name, Brand: item.Brand, Department: item.Department,
				Quantity: qty, Size: item.Size, Notes: item.Notes,
			})
		}
	} else {
		// Fall back to active list
		var err error
		itemsToSave, err = collectListItems(s.db, session.UserID)
		if err != nil {
			dbError(w, err, "Failed to read list")
			return
		}
	}

	if len(itemsToSave) == 0 {
		writeBadRequest(w, "No items to save")
		return
	}

	// Create saved list in a transaction so items are all-or-nothing
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to save list")
		return
	}
	defer tx.Rollback()

	storeName := strings.TrimSpace(req.StoreName)
	result, err := tx.Exec(
		"INSERT INTO saved_lists (user_id, name, store_name) VALUES (?, ?, ?)",
		session.UserID, req.Name, storeName,
	)
	if err != nil {
		dbError(w, err, "Failed to save list")
		return
	}
	savedListID, _ := result.LastInsertId()

	if err := insertSavedListItems(tx, savedListID, itemsToSave); err != nil {
		dbError(w, err, "Failed to save list items")
		return
	}

	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to save list")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"id":         savedListID,
		"name":       req.Name,
		"store_name": storeName,
		"item_count": len(itemsToSave),
	})
}

// handleSavedListUpdate handles PUT /api/saved-lists/{id}
// Replaces saved list items with current unchecked list items.
func (s *Server) handleSavedListUpdate(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	if !s.requireSavedListAccess(w, session.UserID, id) {
		return
	}

	itemsToSave, err := collectListItems(s.db, session.UserID)
	if err != nil {
		dbError(w, err, "Failed to read list")
		return
	}

	if len(itemsToSave) == 0 {
		writeBadRequest(w, "No items to save")
		return
	}

	// Delete old items and insert new ones in a transaction
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to update saved list")
		return
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM saved_list_items WHERE saved_list_id = ?", id); err != nil {
		dbError(w, err, "Failed to update saved list")
		return
	}
	if err := insertSavedListItems(tx, int64(id), itemsToSave); err != nil {
		dbError(w, err, "Failed to update saved list items")
		return
	}

	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to update saved list")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"id":         id,
		"item_count": len(itemsToSave),
	})
}

// handleSavedListDelete handles DELETE /api/saved-lists/{id}
func (s *Server) handleSavedListDelete(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Only delete if owned by someone in the household
	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)
	deleteArgs := append([]interface{}{id}, whereArgs...)
	result, err := s.db.Exec("DELETE FROM saved_lists WHERE id = ? AND "+whereClause, deleteArgs...)
	if err != nil {
		dbError(w, err, "We couldn't delete that list. Please try again.")
		return
	}

	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		writeNotFound(w, "Saved list not found")
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// handleSavedListLoad handles POST /api/saved-lists/{id}/load
// Upserts saved list items into the active list.
func (s *Server) handleSavedListLoad(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	if !s.requireSavedListAccess(w, session.UserID, id) {
		return
	}

	// Get saved list items — collect all before upserting to avoid holding
	// the rows cursor open while doing writes (deadlocks with single-conn pools).
	rows, err := s.db.Query(
		"SELECT name, brand, department, quantity, size, notes FROM saved_list_items WHERE saved_list_id = ?",
		id,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to load saved list"})
		return
	}

	var savedItems []itemData
	for rows.Next() {
		var si itemData
		if err := rows.Scan(&si.Name, &si.Brand, &si.Department, &si.Quantity, &si.Size, &si.Notes); err != nil {
			continue
		}
		savedItems = append(savedItems, si)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[saved-lists] load row iteration error: %v", err)
		rows.Close()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to load saved list"})
		return
	}
	rows.Close()

	// If mode=overwrite, clear household's active list — only after the saved
	// items were read, so a failed read never empties the list.
	if r.URL.Query().Get("mode") == "overwrite" {
		whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID)
		if _, err := s.db.Exec("DELETE FROM list_items WHERE "+whereClause, whereArgs...); err != nil {
			log.Printf("Error clearing list for overwrite: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to clear list"})
			return
		}
	}

	// ensureListItem never raises the quantity of an item already on the
	// list, so loading twice (double tap, retry, two household members)
	// leaves the list as one load did. "added" counts items processed.
	added := 0
	for _, si := range savedItems {
		siEmoji := inferItemEmoji(si.Name, si.Department)
		_, _, err := ensureListItem(s.db, session.UserID, si.Name, si.Brand, si.Department, si.Size, si.Quantity, "app", "", siEmoji)
		if err != nil {
			log.Printf("Error upserting saved list item %q: %v", si.Name, err)
			continue
		}
		added++
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"added":   added,
	})
}

// handleSavedListMerge handles POST /api/saved-lists/{id}/merge
// Adds new items to an existing saved list, skipping items that already exist (by name).
func (s *Server) handleSavedListMerge(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	if !s.requireSavedListAccess(w, session.UserID, id) {
		return
	}

	var req SavedListMergeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Items) > savedListMaxItems {
		writeBadRequest(w, "Too many items.")
		return
	}

	// Get existing item names in this saved list for dedup
	existing := make(map[string]bool)
	rows, err := s.db.Query(
		"SELECT LOWER(name) FROM saved_list_items WHERE saved_list_id = ?", id,
	)
	if err == nil {
		for rows.Next() {
			var name string
			rows.Scan(&name)
			existing[name] = true
		}
		rows.Close()
	}

	added := 0
	for _, item := range req.Items {
		if item.Name == "" || len(item.Name) > savedListMaxNameLen {
			continue
		}
		// Skip duplicates (case-insensitive)
		if existing[strings.ToLower(item.Name)] {
			continue
		}
		qty := item.Quantity
		if qty < 1 {
			qty = 1
		}
		_, err := s.db.Exec(
			"INSERT INTO saved_list_items (saved_list_id, name, brand, department, quantity, size, notes) VALUES (?, ?, ?, ?, ?, ?, ?)",
			id, item.Name, item.Brand, item.Department, qty, item.Size, item.Notes,
		)
		if err != nil {
			log.Printf("[saved-lists] merge insert error: %v", err)
			continue
		}
		existing[strings.ToLower(item.Name)] = true
		added++
	}

	// Update the saved list's updated_at
	s.db.Exec("UPDATE saved_lists SET updated_at = CURRENT_TIMESTAMP WHERE id = ?", id)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"added":   added,
	})
}

// handleSavedListShare handles POST /api/saved-lists/{id}/share
// Creates a shared link to a copy of a saved list frozen now (fork/copy model
// — not live-linked), under the same rules as a list link (createShareLink).
func (s *Server) handleSavedListShare(w http.ResponseWriter, r *http.Request, id int) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if !s.requireSavedListAccess(w, session.UserID, id) {
		return
	}
	s.createShareLink(w, session.UserID, id, func(q dbExecer) (string, error) {
		return savedListSnapshot(q, session.UserID, id)
	})
}

// savedListSnapshot copies saved list listID, as the JSON a saved-list share
// stores: its name, store and items, and the sharer's name. sql.ErrNoRows
// when the list is not (or no longer) the household's of userID.
func savedListSnapshot(q dbExecer, userID string, listID int) (string, error) {
	snap, err := sharerSnapshot(q, userID)
	if err != nil {
		return "", err
	}
	owner, ownerArgs := liveHouseholdItemsSQL("user_id", userID)
	if err := q.QueryRow("SELECT COALESCE(name, ''), COALESCE(store_name, '') FROM saved_lists WHERE id = ? AND "+owner,
		append([]interface{}{listID}, ownerArgs...)...).Scan(&snap.ListName, &snap.StoreName); err != nil {
		return "", err
	}
	rows, err := q.Query(`SELECT name, COALESCE(brand, ''), COALESCE(department, ''), COALESCE(quantity, 1), COALESCE(size, ''), COALESCE(notes, '')
		FROM saved_list_items WHERE saved_list_id = ? ORDER BY id`, listID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var item sharedItem
		if err := rows.Scan(&item.Name, &item.Brand, &item.Department, &item.Quantity, &item.Size, &item.Notes); err != nil {
			return "", err
		}
		snap.Items = append(snap.Items, item)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	b, err := json.Marshal(snap)
	return string(b), err
}

// sharedItemData is a share's frozen items as saved-list item data.
func sharedItemData(snap sharedSnapshot) []itemData {
	items := make([]itemData, 0, len(snap.Items))
	for _, si := range snap.Items {
		items = append(items, itemData{Name: si.Name, Brand: si.Brand, Department: si.Department, Quantity: si.Quantity, Size: si.Size, Notes: si.Notes})
	}
	return items
}

// handleSharedSavedListCopy handles POST /api/shared/{code}/copy
// Creates a personal copy of a shared saved list for the authenticated user,
// from the copy frozen when it was shared.
func (s *Server) handleSharedSavedListCopy(w http.ResponseWriter, r *http.Request, snap sharedSnapshot) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	listName, storeName, items := snap.ListName, snap.StoreName, sharedItemData(snap)

	// Create a new saved list owned by the recipient
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to copy list")
		return
	}
	defer tx.Rollback()

	result, err := tx.Exec(
		"INSERT INTO saved_lists (user_id, name, store_name) VALUES (?, ?, ?)",
		session.UserID, listName, storeName,
	)
	if err != nil {
		dbError(w, err, "Failed to copy list")
		return
	}
	newListID, _ := result.LastInsertId()

	if err := insertSavedListItems(tx, newListID, items); err != nil {
		dbError(w, err, "Failed to copy list items")
		return
	}

	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to copy list")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"id":         newListID,
		"name":       listName,
		"store_name": storeName,
		"item_count": len(items),
	})
}

// handleSharedSavedListAddToList handles POST /api/shared/{code}/add-to-list
// Merges the items of a shared saved list, as frozen when it was shared, into
// the authenticated user's active list.
func (s *Server) handleSharedSavedListAddToList(w http.ResponseWriter, r *http.Request, snap sharedSnapshot) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	added := 0
	alreadyOnList := 0
	for _, si := range sharedItemData(snap) {
		siEmoji := inferItemEmoji(si.Name, si.Department)
		// ensureListItem: an item already on the list keeps its quantity,
		// matching the "already on list" count in the reply.
		_, isNew, err := ensureListItem(s.db, session.UserID, si.Name, si.Brand, si.Department, si.Size, si.Quantity, "app", si.Notes, siEmoji)
		if err != nil {
			log.Printf("[saved-list-share] error upserting item %q: %v", si.Name, err)
			continue
		}
		if isNew {
			added++
		} else {
			alreadyOnList++
		}
	}

	// Build summary message per spec: "Added 8 items, 4 already on list"
	var msg string
	if alreadyOnList > 0 {
		msg = fmt.Sprintf("Added %d items, %d already on list", added, alreadyOnList)
	} else {
		msg = fmt.Sprintf("Added %d items", added)
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":         true,
		"added":           added,
		"already_on_list": alreadyOnList,
		"message":         msg,
	})
}

