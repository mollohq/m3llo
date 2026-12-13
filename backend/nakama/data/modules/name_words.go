package main

// The word list for names (specs/features/MODERATION.md section 5). A crew
// name, a voice channel name or a display name with a listed word is
// refused. Chat is not checked: the list is for names only.
//
// The lists are the LDNOOBW lists of the 8 desktop languages, in
// name_words/ with their license (name_words/README.md).
//
// The match:
//
//   - A name and an entry are folded to lower case and cut into words: runs
//     of letters, digits and marks. An entry matches when its words are in
//     the name in the same order, next to each other. So "ass" matches
//     "Kick Ass" and not "Cassandra".
//   - An entry in a script with no spaces (Chinese, Japanese, Korean) of two
//     or more characters matches anywhere in the name.
//   - An entry of one Chinese or Japanese character matches only a whole
//     word of the name. Many such characters are also parts of common words.
//   - An entry with no letter or digit (an emoji) matches anywhere.

import (
	"embed"
	"strings"
	"sync"
	"unicode"
)

//go:embed name_words/en name_words/de name_words/es name_words/fr name_words/ja name_words/pt name_words/sv name_words/zh
var nameWordFiles embed.FS

var nameWordLangs = []string{"en", "de", "es", "fr", "ja", "pt", "sv", "zh"}

// nameWordList is the parsed list.
type nameWordList struct {
	// phrases are the entries as words, for the word match.
	phrases [][]string
	// anywhere are the entries that match as a part of the name.
	anywhere []string
	// whole are the one-character entries that match a whole word.
	whole map[string]bool
}

var (
	nameWordsOnce sync.Once
	nameWords     *nameWordList
)

// loadNameWords parses the embedded lists once.
func loadNameWords() *nameWordList {
	nameWordsOnce.Do(func() {
		list := &nameWordList{whole: map[string]bool{}}
		for _, lang := range nameWordLangs {
			data, err := nameWordFiles.ReadFile("name_words/" + lang)
			if err != nil {
				panic("name words: " + lang + ": " + err.Error())
			}
			for _, line := range strings.Split(string(data), "\n") {
				list.add(line)
			}
		}
		nameWords = list
	})
	return nameWords
}

func (l *nameWordList) add(entry string) {
	entry = strings.ToLower(strings.TrimSpace(entry))
	if entry == "" {
		return
	}
	words := nameWordSplit(entry)
	switch {
	case len(words) == 0:
		// An emoji or a symbol.
		l.anywhere = append(l.anywhere, entry)
	case hasNoSpaceScript(entry):
		if len([]rune(entry)) >= 2 {
			l.anywhere = append(l.anywhere, entry)
		} else {
			l.whole[entry] = true
		}
	default:
		l.phrases = append(l.phrases, words)
	}
}

// nameWordSplit cuts a lower case text into words: runs of letters, digits
// and marks.
func nameWordSplit(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
	})
}

// hasNoSpaceScript reports whether s has a character of Chinese, Japanese or
// Korean, scripts that do not put spaces between words.
func hasNoSpaceScript(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}

// nameHasListedWord reports whether a cleaned name holds a listed word.
func nameHasListedWord(name string) bool {
	return loadNameWords().matches(name)
}

func (l *nameWordList) matches(name string) bool {
	lower := strings.ToLower(name)
	for _, e := range l.anywhere {
		if strings.Contains(lower, e) {
			return true
		}
	}
	words := nameWordSplit(lower)
	for _, w := range words {
		if l.whole[w] {
			return true
		}
	}
	for _, p := range l.phrases {
		if containsWords(words, p) {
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
