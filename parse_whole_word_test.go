package main

import (
	"sync/atomic"
	"testing"
)

// LST-17: command and meal detection match whole words, not substrings.
// 'jalapeno peppers' holds "no ", 'Marketside salad' starts with "mark", 'oatmeal'
// holds "meal": none of them is a command or a meal request.

// Positive: ordinary groceries that merely contain a command or meal word as part
// of a longer word take the fast add path. Fails on the base: false for each.
func TestIsSimpleAddInput_GroceriesWithCommandSubstrings(t *testing.T) {
	for _, input := range []string{
		"jalapeno peppers",
		"romano cheese",
		"Marketside salad",
		"cappuccino pods",
		"house salad dressing",
		"oatmeal",
		"cookies",
	} {
		if !isSimpleAddInput(input) {
			t.Errorf("isSimpleAddInput(%q) = false, want true: no command or meal word stands alone in it", input)
		}
	}
}

// Negative: real commands, and meal requests, still go to the full parser.
func TestIsSimpleAddInput_CommandsStillDetected(t *testing.T) {
	for _, input := range []string{
		"remove the milk",
		"please remove the milk",
		"no eggs",
		"take off the bread",
		"what's for dinner",
		"actually make it 2",
	} {
		if isSimpleAddInput(input) {
			t.Errorf("isSimpleAddInput(%q) = true, want false: it holds a command or meal word", input)
		}
	}
}

// Negative: capitals and punctuation around a command word do not hide it.
// "NO. eggs" fails on the base, which looked for "no " with a space.
func TestIsSimpleAddInput_PunctuationDoesNotHideACommand(t *testing.T) {
	for _, input := range []string{
		"Remove, the milk",
		"NO. eggs",
		"(delete) eggs",
		"milk. done",
		"\"undo\"",
		"how to make pasta",
		"what's for dinner?",
	} {
		if isSimpleAddInput(input) {
			t.Errorf("isSimpleAddInput(%q) = true, want false: it holds a command or meal word", input)
		}
	}
}

// Whole words only: 'oatmeal' and 'cookies' are items. The first two fail on the base.
func TestIsMealPhrase_WholeWords(t *testing.T) {
	for input, want := range map[string]bool{
		"oatmeal":            false,
		"cookies":            false,
		"Lunchables":         false,
		"mealworms":          false,
		"cooker":             false,
		"dinner for 4":       true,
		"what should I cook": true,
		"meal ideas":         true,
		"Breakfast?":         true,
		"something to make":  true,
		"supper, please":     true,
		"":                   false,
	} {
		if got := isMealPhrase(input); got != want {
			t.Errorf("isMealPhrase(%q) = %v, want %v", input, got, want)
		}
	}
}

// containsPhrase: a run of whole words, punctuation around words ignored.
func TestContainsPhrase(t *testing.T) {
	for _, tc := range []struct {
		text, phrase string
		want         bool
	}{
		{"jalapeno peppers", "no", false},
		{"no eggs", "no", true},
		{"eggs, no", "no", true},
		{"romano cheese", "no", false},
		{"marketside salad", "mark", false},
		{"mark the milk", "mark", true},
		{"house salad", "use", false},
		{"use fage", "use", true},
		{"oatmeal", "meal", false},
		{"a meal", "meal", true},
		{"take off the bread", "take off", true},
		{"take the bread off", "take off", false},
		{"please take, off the bread", "take off", true},
		{"what's for dinner", "what's", true},
		{"what is it", "what's", false},
		{"how to make pasta", "how to make", true},
		{"how to bake", "how to make", false},
		{"what should i cook", "what should", true},
		{"remove, the milk", "remove", true},
		{"\"remove\" milk", "remove", true},
		{"removemilk", "remove", false},
		{"remove", "remove the", false},
		{"milk", "", false},
		{"", "milk", false},
		{"   ", "milk", false},
	} {
		if got := containsPhrase(tc.text, tc.phrase); got != tc.want {
			t.Errorf("containsPhrase(%q, %q) = %v, want %v", tc.text, tc.phrase, got, tc.want)
		}
	}
}

// End to end: a grocery with a command word inside a longer word is answered by
// the fast add path. The full command parser never runs. Fails on the base,
// where 'jalapeno peppers' is sent to the command parser.
func TestParse_GroceryWithCommandSubstring_TakesFastPath(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800031")
	var fast, command int32
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		atomic.AddInt32(&fast, 1)
		return []ParsedItem{{Name: "Jalapeno Peppers", Department: "Produce", Quantity: 1}}, nil
	}
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		atomic.AddInt32(&command, 1)
		return &ParsedCommand{Action: "add", Items: []ParsedItem{{Name: "Jalapeno Peppers"}}}, nil
	}

	resp := l28Say(t, server, cookie, "jalapeno peppers")

	if resp.Action != "add" || resp.Added != 1 {
		t.Errorf("reply = action %q, added %d; want an add of one item", resp.Action, resp.Added)
	}
	if got := atomic.LoadInt32(&fast); got != 1 {
		t.Errorf("fast path parser ran %d times, want 1", got)
	}
	if got := atomic.LoadInt32(&command); got != 0 {
		t.Errorf("command parser ran %d times, want 0: a grocery is not a command", got)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ? AND name = 'Jalapeno Peppers'", userID).Scan(&n)
	if n != 1 {
		t.Errorf("rows named Jalapeno Peppers = %d, want 1", n)
	}
}

// Negative: a command word standing alone still sends the text to the command parser.
func TestParse_RealCommand_StillGoesToCommandParser(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800032")
	createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	var fast, command int32
	server.parseItems = func(apiKey, text string, images []string) ([]ParsedItem, error) {
		atomic.AddInt32(&fast, 1)
		return []ParsedItem{{Name: "Milk"}}, nil
	}
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		atomic.AddInt32(&command, 1)
		return &ParsedCommand{Action: "remove", Items: []ParsedItem{{Name: "Milk"}}, Message: "Removed milk."}, nil
	}

	resp := l28Say(t, server, cookie, "please remove the milk")

	if resp.Action != "remove" || len(resp.Removed) != 1 {
		t.Errorf("reply = action %q, removed %d; want the remove", resp.Action, len(resp.Removed))
	}
	if got := atomic.LoadInt32(&fast); got != 0 {
		t.Errorf("fast path parser ran %d times, want 0", got)
	}
	if got := atomic.LoadInt32(&command); got != 1 {
		t.Errorf("command parser ran %d times, want 1", got)
	}
}

// Inflections: the last word of a command or meal phrase also matches its plural
// and verb forms (+s, +es, +d after e, +ed, +ing, and e-dropped +ing / +ed), as the
// substring test did. Each fails on whole-word matching alone.
func TestIsSimpleAddInput_InflectedCommandsAndMeals(t *testing.T) {
	for _, input := range []string{
		"chicken recipes",
		"recipes with ground beef",
		"meals for the week",
		"cooking ideas",
		"checked off eggs",
		"removed the milk",
		"deleting the bread",
		"unchecked milk",
		"dropping the eggs",
		"dropped the eggs",
		"cancelled the bread",
		"cancelling the bread",
	} {
		if isSimpleAddInput(input) {
			t.Errorf("isSimpleAddInput(%q) = true, want false: it holds an inflected command or meal word", input)
		}
	}
}

// The meal phrases among them are meal requests.
func TestIsMealPhrase_Inflections(t *testing.T) {
	for _, input := range []string{
		"chicken recipes",
		"recipes with ground beef",
		"meals for the week",
		"cooking ideas",
		"making tacos tonight",
		"cooked something new",
		"Dinners this week",
		"lunches for school",
	} {
		if !isMealPhrase(input) {
			t.Errorf("isMealPhrase(%q) = false, want true", input)
		}
	}
}

// containsPhrase with inflections: only the listed suffixes, only whole words.
func TestContainsPhrase_Inflections(t *testing.T) {
	for _, tc := range []struct {
		text, phrase string
		want         bool
	}{
		{"chicken recipes", "recipe", true},
		{"meals for the week", "meal", true},
		{"cooking ideas", "cook", true},
		{"cooked rice", "cook", true},
		{"cooks", "cook", true},
		{"checked off eggs", "check", true},
		{"unchecked milk", "uncheck", true},
		{"removed the milk", "remove", true},
		{"removing the milk", "remove", true},
		{"removes the milk", "remove", true},
		{"deleting the bread", "delete", true},
		{"deleted the bread", "delete", true},
		{"making tacos", "make", true},
		{"switches", "switch", true},
		{"how to making", "how to make", true},
		{"how do i", "how do i", true},
		// Suffixes outside the list, and letters before the word, stay non-matches.
		{"cookies", "cook", false},
		{"cooker", "cook", false},
		{"cookie", "cook", false},
		{"oatmeal", "meal", false},
		{"mealworms", "meal", false},
		{"lunchables", "lunch", false},
		{"jalapeno peppers", "no", false},
		{"marketside salad", "mark", false},
		{"house salad", "use", false},
		{"cookd", "cook", false},
		// Doubled final consonant before +ed / +ing, British double l included.
		{"dropping the eggs", "drop", true},
		{"dropped the eggs", "drop", true},
		{"cancelled that", "cancel", true},
		{"cancelling that", "cancel", true},
		{"dropps", "drop", false},
		{"cookked", "cook", false},
		// Only the last word of a phrase inflects.
		{"takes off", "take off", false},
		{"recipes", "recipes", true},
	} {
		if got := containsPhrase(tc.text, tc.phrase); got != tc.want {
			t.Errorf("containsPhrase(%q, %q) = %v, want %v", tc.text, tc.phrase, got, tc.want)
		}
	}
}
