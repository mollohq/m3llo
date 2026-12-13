package main

import (
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The tests take the entries from the list at run time, so the source names
// no listed word.

func TestPublicCrewListLoads(t *testing.T) {
	l := loadPublicCrewWords()
	if len(l.anywhere) != 13 || len(l.anywhere)+len(l.words) != 51 {
		t.Fatalf("anywhere=%d words=%d, want 13 and 51 in all", len(l.anywhere), len(l.words))
	}
}

// entryText is an entry as a text: its words with a space between them.
func entryText(words []string) string { return strings.Join(words, " ") }

// insideAnAnywhereEntry reports whether s has an entry that matches anywhere.
func insideAnAnywhereEntry(s string) bool {
	for _, e := range loadPublicCrewWords().anywhere {
		if strings.Contains(s, e) {
			return true
		}
	}
	return false
}

func TestEveryEntryMatchesInAnyCase(t *testing.T) {
	l := loadPublicCrewWords()
	var all []string
	all = append(all, l.anywhere...)
	for _, w := range l.words {
		all = append(all, entryText(w))
	}
	for _, e := range all {
		for _, text := range []string{e, strings.ToUpper(e), "The " + e + " Crew", "[" + e + "]"} {
			if !hasPublicCrewWord(text) {
				t.Errorf("%q passes", text)
			}
		}
	}
}

func TestAnywhereEntriesMatchInsideAWord(t *testing.T) {
	for _, e := range loadPublicCrewWords().anywhere {
		if !hasPublicCrewWord("xx" + e + "yy") {
			t.Errorf("an anywhere entry inside a word passes: %q", e)
		}
	}
}

func TestWholeWordEntriesDoNotMatchInsideAWord(t *testing.T) {
	for _, w := range loadPublicCrewWords().words {
		e := entryText(w)
		if insideAnAnywhereEntry(e) {
			continue
		}
		joined := strings.Join(w, "")
		if hasPublicCrewWord("xx" + joined + "yy") {
			t.Errorf("a whole-word entry matches inside a word: %q", e)
		}
	}
}

func TestCommonWordsPass(t *testing.T) {
	for _, text := range []string{
		"raccoon", "Raccoon Squad", "spice", "Spice Rack", "Pakistan", "Pakistan Pros",
		"among", "Among Us crew", "Gato Negro", "Night Owls", "",
	} {
		if hasPublicCrewWord(text) {
			t.Errorf("%q is refused", text)
		}
	}
}

func TestPhraseEntriesMatchAsAPhrase(t *testing.T) {
	var phrases [][]string
	for _, w := range loadPublicCrewWords().words {
		if len(w) == 2 {
			phrases = append(phrases, w)
		}
	}
	if len(phrases) != 2 {
		t.Fatalf("the list has %d two-word entries, want 2", len(phrases))
	}
	for _, p := range phrases {
		if !hasPublicCrewWord(strings.ToUpper(p[0]) + "-" + p[1] + " crew") {
			t.Errorf("the phrase %q with a hyphen passes", entryText(p))
		}
		if hasPublicCrewWord(p[0]+" and "+p[1]) || hasPublicCrewWord(p[1]+" "+p[0]) {
			t.Errorf("the words of %q apart or in the other order match", entryText(p))
		}
	}
}

// listedEntry is a whole-word entry of one word, for the crew tests.
func listedEntry(t *testing.T) string {
	t.Helper()
	for _, w := range loadPublicCrewWords().words {
		if len(w) == 1 && len(w[0]) >= 4 {
			return w[0]
		}
	}
	t.Fatal("the list has no one-word entry")
	return ""
}

func TestCheckPublicCrewText(t *testing.T) {
	w := listedEntry(t)
	bad := "The " + w
	cases := []struct {
		about                             string
		open, wasOpen                     bool
		name, storedName, desc, storedDsc string
		refused                           bool
	}{
		{"create open, listed name", true, false, bad, "", "", "", true},
		{"create open, listed description", true, false, "Owls", "", bad, "", true},
		{"create invite only, listed name", false, false, bad, "", bad, "", false},
		{"rename open crew", true, true, bad, "Owls", "", "", true},
		{"new description of open crew", true, true, "Owls", "Owls", bad, "", true},
		{"invite-only crew becomes open, stored name", true, false, bad, bad, "", "", true},
		{"invite-only crew becomes open, stored description", true, false, "Owls", "Owls", bad, bad, true},
		{"open crew keeps an old name", true, true, bad, bad, bad, bad, false},
		{"invite-only crew renamed", false, false, bad, "Owls", "", "", false},
		{"open crew becomes invite only", false, true, bad, bad, "", "", false},
	}
	for _, c := range cases {
		err := checkPublicCrewText(c.open, c.wasOpen, c.name, c.storedName, c.desc, c.storedDsc)
		if c.refused && err != errPublicCrewWord {
			t.Errorf("%s: err = %v, want PUBLIC_CREW_WORD", c.about, err)
		}
		if !c.refused && err != nil {
			t.Errorf("%s: err = %v, want none", c.about, err)
		}
	}
}

func TestCreateCrewRefusesAListedWordInAnOpenCrewOnly(t *testing.T) {
	w := listedEntry(t)
	nk := newFakeQuestsNk()
	if _, err := CreateCrewRPC(ctxWithUser("own"), testLogger(), nil, nk, `{"name":"The `+w+`"}`); err != errPublicCrewWord {
		t.Fatalf("open crew: err = %v, want PUBLIC_CREW_WORD", err)
	}
	if _, err := CreateCrewRPC(ctxWithUser("own"), testLogger(), nil, nk, `{"name":"Owls","description":"we `+w+`"}`); err != errPublicCrewWord {
		t.Fatalf("open crew description: err = %v, want PUBLIC_CREW_WORD", err)
	}
	if _, err := CreateCrewRPC(ctxWithUser("own"), testLogger(), nil, nk, `{"name":"The `+w+`","invite_only":true}`); err != nil {
		t.Fatalf("invite-only crew: %v", err)
	}
}

func TestUpdateCrewRefusesAListedWordWhenTheCrewIsOrBecomesOpen(t *testing.T) {
	w := listedEntry(t)
	nk := &updateCrewNk{fakeGuestNk: newFakeGuestNk()}
	nk.addMember("crew-1", "owner", "Owner")

	// An invite-only crew takes the word.
	nk.groups["crew-1"] = &api.Group{Id: "crew-1", Name: "Owls"}
	if _, err := UpdateCrewRPC(ctxWithUser("owner"), noopLogger{}, nil, nk, `{"crew_id":"crew-1","name":"The `+w+`"}`); err != nil {
		t.Fatalf("rename of an invite-only crew: %v", err)
	}

	// The switch to open checks the stored name.
	nk.updated = false
	nk.groups["crew-1"] = &api.Group{Id: "crew-1", Name: "The " + w}
	if _, err := UpdateCrewRPC(ctxWithUser("owner"), noopLogger{}, nil, nk, `{"crew_id":"crew-1","open":true}`); err != errPublicCrewWord {
		t.Fatalf("switch to open: err = %v, want PUBLIC_CREW_WORD", err)
	}
	if nk.updated {
		t.Fatal("GroupUpdate ran for a refused switch")
	}

	// An open crew: a rename and a description edit are checked.
	open := &api.Group{Id: "crew-1", Name: "Owls"}
	open.Open = wrapperspb.Bool(true)
	nk.groups["crew-1"] = open
	for _, payload := range []string{
		`{"crew_id":"crew-1","name":"The ` + w + `"}`,
		`{"crew_id":"crew-1","description":"we ` + w + `"}`,
	} {
		if _, err := UpdateCrewRPC(ctxWithUser("owner"), noopLogger{}, nil, nk, payload); err != errPublicCrewWord {
			t.Errorf("%s: err = %v, want PUBLIC_CREW_WORD", payload, err)
		}
	}
}

func TestBuiltinCreateGroupRefusesAListedWordInAnOpenCrew(t *testing.T) {
	w := listedEntry(t)
	in := &api.CreateGroupRequest{Name: "The " + w, Open: true}
	if _, err := BeforeCreateGroup(ctxWithUser("u1"), testLogger(), nil, nil, in); err != errPublicCrewWord {
		t.Fatalf("open: err = %v, want PUBLIC_CREW_WORD", err)
	}
	in.Open = false
	if out, err := BeforeCreateGroup(ctxWithUser("u1"), testLogger(), nil, nil, in); err != nil || out != in {
		t.Fatalf("invite only: out=%v err=%v", out, err)
	}
}
