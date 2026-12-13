package main

import (
	"context"
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

// listedWord returns an entry of the English list that is one word of at
// least four letters, so the tests name no word of the list in the source.
func listedWord(t *testing.T) string {
	t.Helper()
	for _, p := range loadNameWords().phrases {
		if len(p) == 1 && len(p[0]) >= 4 && strings.Trim(p[0], "abcdefghijklmnopqrstuvwxyz") == "" {
			return p[0]
		}
	}
	t.Fatal("the English list has no plain word")
	return ""
}

func TestEveryListLoads(t *testing.T) {
	l := loadNameWords()
	if len(l.phrases) < 600 || len(l.anywhere) < 300 || len(l.whole) < 20 {
		t.Fatalf("phrases=%d anywhere=%d whole=%d: a list is missing", len(l.phrases), len(l.anywhere), len(l.whole))
	}
}

func TestNameWordsMatchWholeWordsOnly(t *testing.T) {
	w := listedWord(t)
	upper := strings.ToUpper(w[:1]) + w[1:]
	for _, name := range []string{w, "the " + upper + " crew", "xx_" + strings.ToUpper(w) + "_xx", "gg." + w} {
		if !nameHasListedWord(name) {
			t.Errorf("%q passes", name)
		}
	}
	for _, name := range []string{"x" + w + "x", w[:len(w)-1], "Night Owls", "Brawl Bros", "Cassandra", "Scunthorpe"} {
		if nameHasListedWord(name) {
			t.Errorf("%q is refused", name)
		}
	}
}

func TestNameWordsInScriptsWithNoSpaces(t *testing.T) {
	// A one-character Chinese entry matches a whole word only: the
	// character is also a part of common words.
	if !loadNameWords().whole["性"] {
		t.Fatal("the test needs the one-character entry of the Chinese list")
	}
	if !nameHasListedWord("性") || !nameHasListedWord("Max 性") {
		t.Error("the entry alone passes")
	}
	if nameHasListedWord("女性") || nameHasListedWord("性格") {
		t.Error("a common word with the character is refused")
	}
	// A longer entry matches anywhere in the name.
	var long string
	for _, e := range loadNameWords().anywhere {
		if hasNoSpaceScript(e) {
			long = e
			break
		}
	}
	if long == "" || !nameHasListedWord("ab"+long+"cd") {
		t.Errorf("a longer entry %q inside a name passes", long)
	}
	// An emoji entry matches anywhere.
	if !nameHasListedWord("crew\U0001F595") {
		t.Error("the emoji entry passes")
	}
}

func TestNamesWithAListedWordAreRefused(t *testing.T) {
	w := listedWord(t)
	if _, err := crewNameFrom("The "+w, ""); err != errNameNotAllowed {
		t.Errorf("crew name: %v, want NAME_NOT_ALLOWED", err)
	}
	if _, err := channelNameFrom(w+" room", ""); err != errNameNotAllowed {
		t.Errorf("channel name: %v, want NAME_NOT_ALLOWED", err)
	}
	if _, err := displayNameFrom(w, func() string { return "" }); err != errNameNotAllowed {
		t.Errorf("display name: %v, want NAME_NOT_ALLOWED", err)
	}
	// A stored name passes: the client sends it with every save.
	if got, err := displayNameFrom(w, func() string { return w }); err != nil || got != w {
		t.Errorf("stored display name: %q %v", got, err)
	}
	if got, err := crewNameFrom("The "+w, "The "+w); err != nil || got != "The "+w {
		t.Errorf("stored crew name: %q %v", got, err)
	}
	// A clean name passes.
	if _, err := crewNameFrom("Night Owls", ""); err != nil {
		t.Errorf("clean crew name: %v", err)
	}
}

// accountNk holds one account for the sign-in name tests.
type accountNk struct {
	runtime.NakamaModule
	user    *api.User
	updates []string
}

func (n *accountNk) AccountGetId(context.Context, string) (*api.Account, error) {
	return &api.Account{User: n.user}, nil
}

func (n *accountNk) AccountUpdateId(_ context.Context, _ string, _ string, _ map[string]interface{}, displayName, _, _, _, _ string) error {
	n.updates = append(n.updates, displayName)
	if displayName != "" {
		n.user.DisplayName = displayName
	}
	return nil
}

func TestASignInNameWithAListedWordIsNotUsed(t *testing.T) {
	w := listedWord(t)
	if got := socialName("xx_" + w); got != "" {
		t.Errorf("socialName = %q, want empty", got)
	}
	if got := socialName("Night Owl"); got != "Night Owl" {
		t.Errorf("socialName of a clean name = %q", got)
	}

	// A Google name with a listed word gets the fallback. A clean name and
	// an empty name stay.
	for _, c := range []struct{ name, want string }{
		{"The " + w, socialNameFallback}, {"Ida", "Ida"}, {"", ""},
	} {
		nk := &accountNk{user: &api.User{Id: "u1", DisplayName: c.name}}
		if err := AfterLinkGoogle(ctxWithUser("u1"), testLogger(), nil, nk, &api.AccountGoogle{}); err != nil {
			t.Fatal(err)
		}
		if nk.user.DisplayName != c.want {
			t.Errorf("google name %q -> %q, want %q", c.name, nk.user.DisplayName, c.want)
		}
	}

	// The email sign-in sets no display name from an address with a listed
	// word, and the sign-in goes on.
	nk := &accountNk{user: &api.User{Id: "u1"}}
	in := &api.AuthenticateEmailRequest{Account: &api.AccountEmail{Email: w + "@example.com"}}
	if err := AfterAuthenticateEmail(ctxWithUser("u1"), testLogger(), nil, nk, &api.Session{}, in); err != nil {
		t.Fatal(err)
	}
	if len(nk.updates) != 1 || nk.updates[0] != "" {
		t.Fatalf("display name updates = %q, want one with no name", nk.updates)
	}
}
