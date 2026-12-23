package main

// The listed words for open crews (specs/features/MODERATION.md section 5).
// The name and the description of an open crew must not have a listed word.
// An invite-only crew, a voice channel name, a display name and chat are not
// checked.
//
// The list is public_crew_words.txt. The match:
//
//   - The text and the entries are folded to lower case.
//   - An entry with a "*" in front matches anywhere in the text.
//   - Every other entry matches whole words. The text is cut into words:
//     runs of letters, digits and marks. An entry of two words matches the
//     two words next to each other, in order. So a whole-word entry does not
//     match a longer word that has it inside.

import (
	_ "embed"
	"strings"
	"sync"
	"unicode"
)

//go:embed public_crew_words.txt
var publicCrewWordsFile string

// publicCrewWordList is the parsed list.
type publicCrewWordList struct {
	// anywhere are the entries that match as a part of the text.
	anywhere []string
	// words are the other entries, cut into words.
	words [][]string
}

var (
	publicCrewWordsOnce sync.Once
	publicCrewWords     *publicCrewWordList
)

// loadPublicCrewWords parses the embedded list once.
func loadPublicCrewWords() *publicCrewWordList {
	publicCrewWordsOnce.Do(func() {
		list := &publicCrewWordList{}
		for _, line := range strings.Split(publicCrewWordsFile, "\n") {
			entry := strings.ToLower(strings.TrimSpace(line))
			switch {
			case entry == "" || strings.HasPrefix(entry, "#"):
			case strings.HasPrefix(entry, "*"):
				list.anywhere = append(list.anywhere, strings.TrimPrefix(entry, "*"))
			default:
				list.words = append(list.words, textWords(entry))
			}
		}
		publicCrewWords = list
	})
	return publicCrewWords
}

// textWords cuts a lower case text into words: runs of letters, digits and
// marks.
func textWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
	})
}

// hasPublicCrewWord reports whether a text has a listed word.
func hasPublicCrewWord(text string) bool {
	l := loadPublicCrewWords()
	lower := strings.ToLower(text)
	for _, e := range l.anywhere {
		if strings.Contains(lower, e) {
			return true
		}
	}
	words := textWords(lower)
	for _, want := range l.words {
		if containsWords(words, want) {
			return true
		}
	}
	return false
}

// containsWords reports whether want is in words, in order and next to each
// other.
func containsWords(words, want []string) bool {
	for i := 0; i+len(want) <= len(words); i++ {
		match := true
		for j, w := range want {
			if words[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// checkPublicCrewText refuses a listed word in the name or the description of
// an open crew. open is the open flag after the change, wasOpen the flag
// before it (false on create). name and description are the values after
// the change, storedName and storedDescription the values before it ("" on
// create). A crew that becomes open has both fields checked. A crew that
// stays open has only the changed fields checked, so a crew can change its
// avatar or a policy with an old name.
func checkPublicCrewText(open, wasOpen bool, name, storedName, description, storedDescription string) error {
	if !open {
		return nil
	}
	if (!wasOpen || name != storedName) && hasPublicCrewWord(name) {
		return errPublicCrewWord
	}
	if (!wasOpen || description != storedDescription) && hasPublicCrewWord(description) {
		return errPublicCrewWord
	}
	return nil
}
