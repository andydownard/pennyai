package main

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// containsPhrase reports whether phrase occurs in lower as a run of whole words.
// Both are split on whitespace and each word loses the punctuation around it, so
// "jalapeno peppers" does not contain "no", "oatmeal" does not contain "meal", and
// "Remove, the milk" (lower-cased) contains "remove". Multi-word phrases such as
// "take off" must appear as consecutive words. The last word of the phrase also
// matches its common inflections (see inflectionOf), so "recipes" contains "recipe"
// and "removed the milk" contains "remove". lower must already be lower-cased.
func containsPhrase(lower, phrase string) bool {
	words, want := phraseWords(lower), phraseWords(phrase)
	if len(want) == 0 {
		return false
	}
	last := len(want) - 1
	for i := 0; i+len(want) <= len(words); i++ {
		j := 0
		for j < last && words[i+j] == want[j] {
			j++
		}
		if j == last && inflectionOf(words[i+j], want[last]) {
			return true
		}
	}
	return false
}

// inflectionOf reports whether word is base or one of its common English
// inflections: base+s, +es, +ed, +ing, and for a base ending in e, +d and the
// e-dropped +ing ("make" -> "making", "remove" -> "removed"), and for a base
// ending consonant-vowel-consonant the doubled +ed / +ing ("dropped"). No other suffix
// counts, so "cookies" and "cooker" are not forms of "cook".
func inflectionOf(word, base string) bool {
	if word == base {
		return true
	}
	rest, ok := strings.CutPrefix(word, base)
	if ok {
		switch rest {
		case "s", "es", "ed", "ing":
			return true
		case "d":
			return strings.HasSuffix(base, "e")
		}
		// A base ending consonant-vowel-consonant doubles that consonant
		// before +ed / +ing ("dropped", "cancelling", British double l).
		if n := len(base); n >= 3 && len(rest) > 1 && rest[0] == base[n-1] &&
			(rest[1:] == "ed" || rest[1:] == "ing") &&
			isConsonant(base[n-3]) && !isConsonant(base[n-2]) &&
			isConsonant(base[n-1]) && !strings.ContainsRune("wxy", rune(base[n-1])) {
			return true
		}
	}
	if stem, ok := strings.CutSuffix(base, "e"); ok && stem != "" {
		return word == stem+"ing"
	}
	return false
}

// isConsonant reports whether b is an ASCII letter other than a, e, i, o, u.
func isConsonant(b byte) bool {
	return b >= 'a' && b <= 'z' && !strings.ContainsRune("aeiou", rune(b))
}

// phraseWords splits s on whitespace and trims punctuation and symbols from both
// ends of each word. A word that is nothing but those ("&", "...") is dropped.
func phraseWords(s string) []string {
	var words []string
	for _, field := range strings.Fields(s) {
		w := strings.TrimFunc(field, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSymbol(r) })
		if w != "" {
			words = append(words, w)
		}
	}
	return words
}

// isSimpleAddInput returns true if the text looks like plain grocery items to add
// (not a command like remove/check/save/search/recipe). This enables a fast path
// that skips the full command parser and its web search tool, cutting latency from
// 10-30s to 1-3s for simple adds.
func isSimpleAddInput(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}

	// Command words and phrases that require the full parser. They match as whole
	// words, so "jalapeno peppers" is not a "no" and "Marketside" is not a "mark".
	commandPrefixes := []string{
		"remove", "delete", "drop", "take off", "take out",
		"check", "uncheck", "mark", "got the", "we got",
		"save", "load", "open", "pull up", "what lists", "what saved",
		"clear", "undo", "restore", "bring back",
		"update", "change", "switch", "use ", "make the",
		"share", "invite",
		"done", "finished", "checkout", "at checkout",
		"recipe", "how to make", "how do i", "how do you",
		"what is", "what's", "is it", "should i", "tell me about",
		"help", "never mind", "cancel",
		"actually", "wait", "no ",
	}
	for _, prefix := range commandPrefixes {
		if containsPhrase(lower, strings.TrimSpace(prefix)) {
			return false
		}
	}

	// Meal phrases need the full parser for recipe search
	if isMealPhrase(text) {
		return false
	}

	return true
}

// parseFailedMessage is Penny's reply when the command parser fails and the text is
// not one short plain item. It says the list is unchanged because it is.
const parseFailedMessage = "I couldn't do that just now. Your list is unchanged. Please try again in a minute."

// fallbackItemName returns the one list item to write when the command parser has
// failed, or "" when nothing may be written. Only a short plain item qualifies: not
// a command or meal request, no comma or newline, 60 bytes at most. The name is the
// text with tags stripped and trimmed, and it must itself still read as a plain item
// (so tags cannot hide a command, and "<b></b>" is nothing).
func fallbackItemName(text string) string {
	if !isSimpleAddInput(text) || len(text) > 60 || strings.ContainsAny(text, ",\n") {
		return ""
	}
	name := strings.TrimSpace(stripHTML(text))
	if !isSimpleAddInput(name) {
		return ""
	}
	return name
}

// handleTextCommand processes natural language text commands via Claude parsing.
func (s *Server) handleTextCommand(w http.ResponseWriter, r *http.Request, session Session, text string, hhIDs []string) {
	start := time.Now()

	// --- FAST PATH: simple grocery items bypass the full command parser ---
	// This uses cachedParseItems (simpler prompt, no web search, cached results)
	// instead of parseCommandWithClaude (massive prompt, web search enabled).
	if isSimpleAddInput(text) {
		parsed, err := s.cachedParseItems(s.config.AnthropicAPIKey, text, nil)
		if err == nil && len(parsed) > 0 {
			added, skippedItems := addParsedItems(s.db, session.UserID, parsed, "app")
			resp := ParseResponse{
				Action:  "add",
				Items:   added,
				Skipped: skippedItems,
				Added:   len(added),
			}
			// Generate a friendly message
			if len(added) == 1 {
				resp.Message = fmt.Sprintf("Added %s!", added[0].Name)
			} else if len(added) > 1 {
				names := make([]string, len(added))
				for i, a := range added {
					names[i] = a.Name
				}
				if len(names) <= 3 {
					resp.Message = fmt.Sprintf("Added %s!", strings.Join(names, ", "))
				} else {
					resp.Message = fmt.Sprintf("Added %d items!", len(added))
				}
			}

			s.enrichAddedItems(session.UserID, added, parsed, &resp)

			// Record learning signals async
			if len(added) > 0 {
				go func(uid string, items []ListItem) {
					defer recoverBackground("recordItemSignals")
					for _, item := range items {
						s.recordSignal(uid, "item_added", item.Department, item.Brand, map[string]interface{}{
							"name": item.Name, "source": item.Source,
						})
					}
				}(session.UserID, added)
			}

			if resp.Items == nil {
				resp.Items = []ListItem{}
			}
			if resp.Skipped == nil {
				resp.Skipped = []SkippedItem{}
			}
			log.Printf("[parse] fast-path add for user %s: %d characters → %d items in %v", session.UserID, utf8.RuneCountInString(text), len(added), time.Since(start))
			writeJSON(w, http.StatusCreated, resp)
			s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
			return
		}
		// Fast path failed — fall through to full parser
		log.Printf("[parse] fast-path failed for user %s (%d characters), falling back to full parser: %v", session.UserID, utf8.RuneCountInString(text), err)
	}

	// --- FULL PATH: commands, searches, updates, etc. ---
	// If the client requests async processing (has SSE connection), return 202
	// immediately and process in the background. Otherwise process synchronously.
	// The 202 is honoured only while this user has a live stream: the result is
	// pushed to that stream alone, so without one the answer must be in the response.
	wantAsync := r.Header.Get("X-Async") == "1" && s.hasSSEClient(session.UserID)
	if wantAsync {
		writeJSON(w, http.StatusAccepted, ParseResponse{
			Action:  "processing",
			Message: "Working on it...",
			Items:   []ListItem{},
			Skipped: []SkippedItem{},
		})
		safeGo("executeSlowPathCommand", func() { s.executeSlowPathCommand(session, text, hhIDs, start) })
		return
	}

	// Synchronous path (tests, email webhook, clients without SSE)
	resp := s.buildSlowPathResponse(session, text, hhIDs, start)
	writeJSON(w, http.StatusCreated, resp)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// executeSlowPathCommand runs the full Claude command parser in the background
// and pushes the result to the client via SSE.
func (s *Server) executeSlowPathCommand(session Session, text string, hhIDs []string, start time.Time) {
	resp := s.buildSlowPathResponse(session, text, hhIDs, start)
	s.broadcastCommandResult(session.UserID, resp)
	s.broadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// buildSlowPathResponse runs the full Claude command parser and returns the response.
// Used by both sync (HTTP 201) and async (SSE push) paths.
func (s *Server) buildSlowPathResponse(session Session, text string, hhIDs []string, start time.Time) ParseResponse {
	// Get current list items so the LLM can reference them
	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID, hhIDs)
	rows, err := s.db.Query(
		"SELECT "+listItemColumns+" FROM "+listItemJoins+" WHERE li."+whereClause+" ORDER BY li.name",
		whereArgs...,
	)
	var currentItems []ListItem
	if err == nil {
		for rows.Next() {
			item, err := scanListItem(rows)
			if err == nil {
				currentItems = append(currentItems, item)
			}
		}
		rows.Close()
	}

	// Get user name for personalized messages
	var userName string
	s.db.QueryRow("SELECT COALESCE(name,'') FROM users WHERE id = ?", session.UserID).Scan(&userName)
	firstName := strings.Split(strings.TrimSpace(userName), " ")[0]

	// Build learning context for Penny's system prompt
	learningCtx := s.buildLearningContext(session.UserID)

	needsEnrichment := false
	cmd, err := s.parseCommand(s.config.AnthropicAPIKey, text, currentItems, firstName, learningCtx)
	if err != nil {
		// None of these branches logs the user's text: the cause is the error.
		if isMealPhrase(text) {
			// Don't add meal phrases as literal list items — give a helpful response instead
			log.Printf("[parse] command error for user %s: %v — meal phrase, nothing added", session.UserID, err)
			cmd = &ParsedCommand{
				Action:  "search",
				Items:   []ParsedItem{},
				Message: "I'd love to help with that! Try telling me the specific ingredients you need — like 'chicken, rice, broccoli, soy sauce'. I'll add them to your list right away!",
			}
		} else if name := fallbackItemName(text); name != "" {
			// One short plain item survives an outage: add it, and let the enrichment
			// retry fill in its department, brand and emoji.
			log.Printf("[parse] command error for user %s: %v — adding it as one plain item", session.UserID, err)
			cmd = &ParsedCommand{
				Action:  "add",
				Items:   []ParsedItem{{Name: name, Department: "Other", Quantity: 1}},
				Message: fmt.Sprintf("Added %s to your list!", name),
			}
			needsEnrichment = true
		} else {
			// A command, a list or a paragraph cannot be written as one item: it would
			// put the sentence on the shared list, or do the opposite of what was asked
			// ("remove the bread" becoming an item named "remove the bread"). Change
			// nothing, in the same non-mutating shape the meal-phrase reply uses.
			log.Printf("[parse] command error for user %s: %v — nothing added", session.UserID, err)
			cmd = &ParsedCommand{
				Action:  "search",
				Items:   []ParsedItem{},
				Message: parseFailedMessage,
			}
		}
	}

	resp := ParseResponse{
		Action:  cmd.Action,
		Message: cmd.Message,
		Items:   []ListItem{},
		Skipped: []SkippedItem{},
	}

	switch cmd.Action {
	case "remove":
		for _, p := range cmd.Items {
			if p.Name == "" {
				continue
			}
			for _, existing := range currentItems {
				if strings.EqualFold(existing.Name, p.Name) || strings.EqualFold(existing.Brand+" "+existing.Name, p.Name) {
					delArgs := append([]interface{}{existing.ID}, whereArgs...)
					// Saves the trip for a swapped item in the same transaction.
					if _, err := s.deleteListItemsSavingTrip(session.UserID, "DELETE FROM list_items WHERE id = ? AND "+whereClause, delArgs...); err != nil {
						log.Printf("[parse] remove item error: %v", err)
					}
					resp.Removed = append(resp.Removed, existing)
					break
				}
			}
		}
	case "check":
		for _, p := range cmd.Items {
			if p.Name == "" {
				continue
			}
			for _, existing := range currentItems {
				if strings.EqualFold(existing.Name, p.Name) && !existing.Checked {
					chkArgs := append([]interface{}{session.UserID, existing.ID}, whereArgs...)
					if _, err := s.db.Exec("UPDATE list_items SET checked = 1, checked_by = ?, checked_at = CURRENT_TIMESTAMP, version = version + 1 WHERE id = ? AND checked = 0 AND "+whereClause, chkArgs...); err != nil {
						log.Printf("[parse] check item error: %v", err)
					}
					existing.Checked = true
					resp.Checked = append(resp.Checked, existing)
					break
				}
			}
		}
	case "uncheck":
		for _, p := range cmd.Items {
			if p.Name == "" {
				continue
			}
			for _, existing := range currentItems {
				if strings.EqualFold(existing.Name, p.Name) && existing.Checked {
					unchkArgs := append([]interface{}{existing.ID}, whereArgs...)
					if _, err := s.db.Exec("UPDATE list_items SET checked = 0, checked_by = NULL, checked_at = NULL, version = version + 1 WHERE id = ? AND checked = 1 AND "+whereClause, unchkArgs...); err != nil {
						log.Printf("[parse] uncheck item error: %v", err)
					}
					existing.Checked = false
					existing.CheckedByID, existing.CheckedByName = nil, nil
					resp.Checked = append(resp.Checked, existing)
					break
				}
			}
		}
	case "update":
		for _, p := range cmd.Items {
			if p.Name == "" {
				continue
			}
			for _, existing := range currentItems {
				if strings.EqualFold(existing.Name, p.Name) {
					var setClauses []string
					var setArgs []interface{}
					if p.NewName != "" && !strings.EqualFold(p.NewName, existing.Name) {
						setClauses = append(setClauses, "name = ?")
						setArgs = append(setArgs, p.NewName)
					}
					if p.Quantity > 0 {
						setClauses = append(setClauses, "quantity = ?")
						setArgs = append(setArgs, p.Quantity)
					}
					if p.Size != "" {
						setClauses = append(setClauses, "size = ?")
						setArgs = append(setArgs, p.Size)
					}
					if p.Brand != "" {
						setClauses = append(setClauses, "brand = ?")
						setArgs = append(setArgs, p.Brand)
					}
					if p.Department != "" {
						setClauses = append(setClauses, "department = ?")
						setArgs = append(setArgs, p.Department)
					}
					if p.Notes != "" {
						setClauses = append(setClauses, "notes = ?")
						setArgs = append(setArgs, p.Notes)
					}
					if len(setClauses) > 0 {
						query := "UPDATE list_items SET " + strings.Join(setClauses, ", ") + " WHERE id = ? AND " + whereClause
						setArgs = append(setArgs, existing.ID)
						setArgs = append(setArgs, whereArgs...)
						if _, err := s.db.Exec(query, setArgs...); err != nil {
							log.Printf("[parse] update item error: %v", err)
						}
						updated, err := getItemByID(s.db, existing.ID, session.UserID)
						if err == nil {
							resp.Updated = append(resp.Updated, updated)
						}
					}
					break
				}
			}
		}
	case "save":
		name := cmd.SaveName
		if name == "" {
			name = "Saved List"
		}
		storeName := strings.TrimSpace(cmd.StoreName)
		itemsToSave, err := collectListItems(s.db, session.UserID)
		if err == nil && len(itemsToSave) > 0 {
			tx, err := s.db.Begin()
			if err == nil {
				result, err := tx.Exec("INSERT INTO saved_lists (user_id, name, store_name) VALUES (?, ?, ?)", session.UserID, name, storeName)
				if err == nil {
					savedListID, _ := result.LastInsertId()
					insertSavedListItems(tx, savedListID, itemsToSave)
					tx.Commit()
				} else {
					tx.Rollback()
				}
			}
		}
	case "clear":
		resp.Action = "clear"
	case "restore":
		added, found, err := restoreClearedStash(s.db, session.UserID)
		switch {
		case err != nil:
			// Nothing was restored and the stash is intact, so Undo can be
			// tried again.
			log.Printf("[parse] restore stash error for user %s: %v", session.UserID, err)
			resp.Message = parseFailedMessage
		case !found:
			resp.Message = "I don't have anything to restore right now."
		default:
			resp.Items = added
			resp.Added = len(added)
			resp.Message = cmd.Message
		}
	case "share":
		resp.Action = "share"
		resp.Message = cmd.Message
	case "load_saved_list":
		s.executeLoadSavedList(cmd, session, hhIDs, &resp)
	case "delete_saved_list":
		s.executeDeleteSavedList(cmd, session, hhIDs, &resp)
	case "done_shopping":
		resp.Action = "done_shopping"
		resp.Message = cmd.Message
		// The trip the receipt will prove (build requirement 5).
		if tripID, err := currentTripFor(s.db, session.UserID); err != nil {
			log.Printf("[parse] trip snapshot for user %s failed: %v", session.UserID, err)
		} else {
			resp.TripID = tripID
		}
		if resp.Message == "" {
			resp.Message = "Nice trip! Want to snap a photo of your receipt? I'll check off what you got."
		}
	case "search":
		resp.Action = "search"
		resp.Message = cmd.Message
		if len(cmd.Items) > 0 {
			added, skippedItems := addParsedItems(s.db, session.UserID, cmd.Items, "app")
			resp.Items = added
			resp.Skipped = skippedItems
			resp.Added = len(added)
		}
	case "update_preference":
		for _, item := range cmd.Items {
			// The category names an item exactly. A substring pattern rebranded every
			// unchecked item whose name held the word ("milk" took Oat Milk and Milk
			// Chocolate), and a blank category matched them all.
			category := strings.ToLower(strings.TrimSpace(item.Name))
			if item.Brand == "" || category == "" {
				continue
			}
			recordBrandChoice(s.db, session.UserID, category, item.Brand, "command")
			pinBrandPreference(s.db, session.UserID, category)
			updateArgs := append(append([]interface{}{item.Brand}, whereArgs...), category)
			s.db.Exec("UPDATE list_items SET brand = ? WHERE "+whereClause+" AND checked = 0 AND LOWER(name) = ?",
				updateArgs...)
		}
		resp.Message = cmd.Message
	default:
		// Default "add" action
		added, skippedItems := addParsedItems(s.db, session.UserID, cmd.Items, "app")
		resp.Items = added
		resp.Skipped = skippedItems
		resp.Added = len(added)

		// Merge Claude-level skipped (ambiguous/unparseable) items into the response
		if len(cmd.Skipped) > 0 {
			for _, s := range cmd.Skipped {
				resp.Skipped = append(resp.Skipped, SkippedItem{
					Parsed:   ParsedItem{Name: s.Text},
					Reason:   s.Reason,
					RawInput: s.Text,
				})
			}
		}

		// Build partial success message when there are both added items AND skipped items
		if len(added) > 0 && len(cmd.Skipped) > 0 {
			skippedTexts := make([]string, 0, len(cmd.Skipped))
			for _, s := range cmd.Skipped {
				skippedTexts = append(skippedTexts, "'"+s.Text+"'")
			}
			partialMsg := fmt.Sprintf("Added %d item%s", len(added), pluralS(len(added)))
			partialMsg += fmt.Sprintf(". I wasn't sure about: %s — try being more specific!", strings.Join(skippedTexts, ", "))
			// Only override if Claude didn't already provide a message mentioning the skipped items
			if resp.Message == "" || !strings.Contains(strings.ToLower(resp.Message), "sure about") {
				resp.Message = partialMsg
			}
		}

		s.enrichAddedItems(session.UserID, added, cmd.Items, &resp)
		// Flag fallback items for async enrichment retry
		if needsEnrichment {
			for _, item := range added {
				s.db.Exec("UPDATE list_items SET needs_enrichment = 1 WHERE id = ?", item.ID)
			}
			safeGo("retryEnrichItems", func() { s.retryEnrichItems(session.UserID) })
		}
	}

	if resp.Items == nil {
		resp.Items = []ListItem{}
	}
	if resp.Skipped == nil {
		resp.Skipped = []SkippedItem{}
	}
	if resp.Items == nil {
		resp.Items = []ListItem{}
	}
	if resp.Skipped == nil {
		resp.Skipped = []SkippedItem{}
	}
	log.Printf("[parse] full-path for user %s: %d characters → action=%s in %v", session.UserID, utf8.RuneCountInString(text), resp.Action, time.Since(start))
	return resp
}

// handleImageParse processes image-based item parsing requests.
func (s *Server) handleImageParse(w http.ResponseWriter, session Session, text string, images []string) {
	// One capture per photo and text (FIX_LIST row 31): a replayed photo, a
	// double tap or a client retry adds nothing and raises no quantity. The
	// claim is a unique row, taken before the model runs; a failed parse
	// gives it back so the shopper can try again.
	captureHash := photoCaptureHash(text, images)
	claimed, err := claimPhotoCapture(s.db, session.UserID, captureHash)
	if err != nil {
		dbError(w, err, "We couldn't understand that right now. Please try again.")
		return
	}
	if !claimed {
		writeJSON(w, http.StatusOK, ParseResponse{
			Items:   []ListItem{},
			Skipped: []SkippedItem{},
			Action:  "photo_duplicate",
			Message: "I already added the items from this photo.",
		})
		return
	}

	parsed, err := s.cachedParseItems(s.config.AnthropicAPIKey, text, images)
	if err != nil {
		releasePhotoCapture(s.db, session.UserID, captureHash)
		log.Printf("[parse] error for user %s: %v", session.UserID, err)
		dbError(w, err, "We couldn't understand that right now. Please try again.")
		return
	}

	added, skippedItems := addParsedItems(s.db, session.UserID, parsed, "app")

	resp := ParseResponse{
		Items:   added,
		Skipped: skippedItems,
		Added:   len(added),
	}
	s.enrichAddedItems(session.UserID, added, parsed, &resp)

	if resp.Items == nil {
		resp.Items = []ListItem{}
	}
	if resp.Skipped == nil {
		resp.Skipped = []SkippedItem{}
	}

	// Record learning signals for added items (async)
	if len(added) > 0 {
		go func(uid string, items []ListItem) {
			defer recoverBackground("recordItemSignals")
			for _, item := range items {
				s.recordSignal(uid, "item_added", item.Department, item.Brand, map[string]interface{}{
					"name": item.Name, "source": item.Source,
				})
			}
		}(session.UserID, added)
	}

	writeJSON(w, http.StatusCreated, resp)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

