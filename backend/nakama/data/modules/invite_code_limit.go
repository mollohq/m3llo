package main

import (
	"sync"
	"time"

	"github.com/heroiclabs/nakama-common/runtime"
)

// The limit on invite code lookups (specs/features/CREW-INVITES.md section 2).
//
// Only a code that does not exist counts. One account has its own limit, and
// all callers share a second one: the invite page and a client before sign-in
// have no account. Over the shared limit a code from the secure source still
// resolves, and every other code gets the answer of a code that does not
// exist. So a caller who sends wrong codes cannot close the links that crews
// make now.
const (
	inviteGuessWindow       = 10 * time.Minute
	inviteGuessesPerAccount = 10
	inviteGuessesShared     = 60
)

// errInviteTooManyTries has code 9. The clients show code 8 of a join as
// "This crew is full." The invite page looks for the words "too many join
// attempts" (mello-site lounge/voice.js).
var errInviteTooManyTries = runtime.NewError("too many join attempts, try again later", 9)

// guessCount counts the guesses of one window.
type guessCount struct {
	start time.Time
	n     int
}

// inviteGuess is one lookup. shared is false when the shared limit was
// reached before it.
type inviteGuess struct {
	userID string
	shared bool
}

type inviteGuessLimiter struct {
	now func() time.Time

	mu       sync.Mutex
	accounts map[string]*guessCount // user id -> wrong codes
	shared   guessCount
	warned   bool // the log has the line of this window
}

func newInviteGuessLimiter(now func() time.Time) *inviteGuessLimiter {
	return &inviteGuessLimiter{now: now, accounts: make(map[string]*guessCount)}
}

var inviteGuesses = newInviteGuessLimiter(time.Now)

// take counts a lookup before the storage read, so that calls at the same
// time cannot pass the limit together. It returns false when the account is
// at its limit. giveBack takes the count back for a lookup that was no guess.
func (l *inviteGuessLimiter) take(userID string) (inviteGuess, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.shared.start) >= inviteGuessWindow {
		l.shared = guessCount{start: now}
		l.warned = false
		for id, c := range l.accounts {
			if now.Sub(c.start) >= inviteGuessWindow {
				delete(l.accounts, id)
			}
		}
	}
	if userID != "" {
		c := l.accounts[userID]
		if c == nil || now.Sub(c.start) >= inviteGuessWindow {
			c = &guessCount{start: now}
			l.accounts[userID] = c
		}
		if c.n >= inviteGuessesPerAccount {
			return inviteGuess{}, false
		}
		c.n++
	}
	g := inviteGuess{userID: userID, shared: l.shared.n < inviteGuessesShared}
	if g.shared {
		l.shared.n++
	}
	return g, true
}

func (l *inviteGuessLimiter) giveBack(g inviteGuess) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if g.shared && l.shared.n > 0 {
		l.shared.n--
	}
	if c := l.accounts[g.userID]; c != nil {
		if c.n--; c.n <= 0 {
			delete(l.accounts, g.userID)
		}
	}
}

// refuseShared is the answer over the shared limit. The log gets one line in
// each window.
func (l *inviteGuessLimiter) refuseShared(logger runtime.Logger) error {
	l.mu.Lock()
	first := !l.warned
	l.warned = true
	l.mu.Unlock()
	if first {
		logger.Warn("invite codes: %d lookups of codes that do not exist in %s. Until the window ends only codes from the secure source resolve", inviteGuessesShared, inviteGuessWindow)
		noteEvent("invite_codes_limited", "", "")
	}
	return errInviteTooManyTries
}
