package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

const (
	testDesktopClientID = "desktop-id.apps.example"
	testIOSClientID     = "ios-id.apps.example"
)

// signInLog keeps the lines that a hook writes.
type signInLog struct {
	noopLogger
	lines *[]string
}

func newSignInLog() signInLog { return signInLog{lines: &[]string{}} }
func (l signInLog) Info(format string, v ...interface{}) {
	*l.lines = append(*l.lines, "info "+fmt.Sprintf(format, v...))
}
func (l signInLog) Warn(format string, v ...interface{}) {
	*l.lines = append(*l.lines, "warn "+fmt.Sprintf(format, v...))
}
func (l signInLog) WithField(string, interface{}) runtime.Logger     { return l }
func (l signInLog) WithFields(map[string]interface{}) runtime.Logger { return l }

// unsignedToken has the three parts of a token and a signature that is worth
// nothing. The audience check reads the claims only. Nakama checks the
// signature after the hook.
func unsignedToken(claims map[string]interface{}) string {
	part := func(v interface{}) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return part(map[string]string{"alg": "RS256", "kid": "k"}) + "." + part(claims) + ".c2ln"
}

// ---- custom sign-in: Discord, Twitch, Steam ----

func TestCustomSignInNeedsAKnownProvider(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account *api.AccountCustom
	}{
		{"no account", nil},
		{"no vars", &api.AccountCustom{Id: "some-id"}},
		{"vars with no provider", &api.AccountCustom{Id: "some-id", Vars: map[string]string{"other": "x"}}},
		{"empty provider", &api.AccountCustom{Id: "some-id", Vars: map[string]string{"provider": ""}}},
		{"unknown provider", &api.AccountCustom{Id: "some-id", Vars: map[string]string{"provider": "myspace"}}},
		{"provider in other case", &api.AccountCustom{Id: "some-id", Vars: map[string]string{"provider": "Discord"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := BeforeAuthenticateCustom(context.Background(), noopLogger{}, nil, nil, &api.AuthenticateCustomRequest{Account: tc.account})
			if out != nil || errCode(err) != 7 {
				t.Errorf("sign-in: out=%v err=%v, want no request and PERMISSION_DENIED", out, err)
			}
			link, err := BeforeLinkCustom(ctxWithUser("user_1"), noopLogger{}, nil, nil, tc.account)
			if link != nil || errCode(err) != 7 {
				t.Errorf("link: out=%v err=%v, want no request and PERMISSION_DENIED", link, err)
			}
		})
	}
}

// ---- Discord: the token must be made for m3llo ----

// discordAnswer is what Discord says about a token: the app that it was made
// for and the user who gave it.
func discordAnswer(appID, userID string) string {
	return fmt.Sprintf(`{"application":{"id":%q,"name":"an app"},"scopes":["identify"],"user":{"id":%q,"username":"dana"}}`, appID, userID)
}

func TestDiscordTokenMustBeMadeForOurApp(t *testing.T) {
	const ours, dana = "100000000000000001", "200000000000000002"
	for _, tc := range []struct {
		name     string
		clientID string
		status   int
		answer   string
		pass     bool
		asked    int
	}{
		{"made for our app", ours, 200, discordAnswer(ours, dana), true, 1},
		{"made for another app", ours, 200, discordAnswer("300000000000000003", dana), false, 1},
		{"the answer names no app", ours, 200, `{"user":{"id":"200000000000000002","username":"dana"}}`, false, 1},
		{"the answer names no user", ours, 200, `{"application":{"id":"100000000000000001"},"scopes":["email"]}`, false, 1},
		{"the user has no id", ours, 200, discordAnswer(ours, ""), false, 1},
		{"the answer is no JSON", ours, 200, `<html>`, false, 1},
		{"Discord refuses the token", ours, 401, `{"message":"401: Unauthorized"}`, false, 1},
		{"no client id is configured", "", 200, discordAnswer(ours, dana), false, 0},
		{"no client id is configured and no app is named", "", 200, discordAnswer("", dana), false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(discordClientIDEnv, tc.clientID)
			var asked []string
			providerAnswersWith(t, func(r *http.Request) (int, string, error) {
				asked = append(asked, r.URL.String()+" "+r.Header.Get("Authorization"))
				return tc.status, tc.answer, nil
			})
			account := func() *api.AccountCustom {
				return &api.AccountCustom{Id: "a-token", Vars: map[string]string{"provider": "discord"}}
			}
			signIn, signInErr := BeforeAuthenticateCustom(context.Background(), noopLogger{}, nil, nil, &api.AuthenticateCustomRequest{Account: account()})
			link, linkErr := BeforeLinkCustom(ctxWithUser("user_1"), noopLogger{}, nil, nil, account())

			if tc.pass {
				if signInErr != nil || signIn.GetAccount().GetId() != "discord_"+dana || signIn.GetUsername() != "dana" {
					t.Errorf("sign-in: %v, %v, want the account of the user", signIn, signInErr)
				}
				if linkErr != nil || link.GetId() != "discord_"+dana {
					t.Errorf("link: %v, %v, want the account of the user", link, linkErr)
				}
			} else {
				if signIn != nil || errCode(signInErr) != 16 {
					t.Errorf("sign-in: out=%v err=%v, want no request and UNAUTHENTICATED", signIn, signInErr)
				}
				if link != nil || errCode(linkErr) != 16 {
					t.Errorf("link: out=%v err=%v, want no request and UNAUTHENTICATED", link, linkErr)
				}
			}
			if len(asked) != 2*tc.asked {
				t.Errorf("Discord was asked %d times, want %d for each of the two", len(asked), tc.asked)
			}
			for _, a := range asked {
				if a != "https://discord.com/api/v10/oauth2/@me Bearer a-token" {
					t.Errorf("asked %q", a)
				}
			}
		})
	}
}

// ---- Google and Apple: the token must be made for m3llo ----

func TestTokenAudience(t *testing.T) {
	allowed := []string{testDesktopClientID, testIOSClientID}
	ours := unsignedToken(map[string]interface{}{"aud": testDesktopClientID, "azp": testDesktopClientID})
	for _, tc := range []struct {
		name    string
		token   string
		allowed []string
		pass    bool
	}{
		{"made for the desktop app", ours, allowed, true},
		{"made for the iOS app", unsignedToken(map[string]interface{}{"aud": testIOSClientID, "azp": testIOSClientID}), allowed, true},
		{"no azp, as Apple does", unsignedToken(map[string]interface{}{"aud": testIOSClientID}), allowed, true},
		{"made for another app", unsignedToken(map[string]interface{}{"aud": "other", "azp": "other"}), allowed, false},
		{"requested by another app", unsignedToken(map[string]interface{}{"aud": testDesktopClientID, "azp": "other"}), allowed, false},
		{"azp is not a text", unsignedToken(map[string]interface{}{"aud": testDesktopClientID, "azp": 7}), allowed, false},
		{"no aud", unsignedToken(map[string]interface{}{"azp": testDesktopClientID}), allowed, false},
		{"empty aud", unsignedToken(map[string]interface{}{"aud": ""}), allowed, false},
		{"a list of audiences", unsignedToken(map[string]interface{}{"aud": []string{testDesktopClientID, "other"}}), allowed, false},
		{"empty token", "", allowed, false},
		{"a word", "probe", allowed, false},
		{"three parts that are no token", "x.y.z", allowed, false},
		{"four parts", ours + ".x", allowed, false},
		{"claims are no JSON object", "e30." + base64.RawURLEncoding.EncodeToString([]byte(`null`)) + ".c2ln", allowed, false},
		{"too long", ours + strings.Repeat("A", 20000), allowed, false},
		{"no client id is configured", ours, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkTokenAudience(tc.token, tc.allowed)
			if tc.pass != (err == nil) {
				t.Fatalf("err = %v, want pass = %v", err, tc.pass)
			}
		})
	}
}

func TestGoogleAndAppleHooksReadTheClientIDs(t *testing.T) {
	tokenFor := func(id string) string { return unsignedToken(map[string]interface{}{"aud": id, "azp": id}) }
	hooks := map[string]func(string) (bool, error){
		"google sign-in": func(tok string) (bool, error) {
			out, err := BeforeAuthenticateGoogle(context.Background(), noopLogger{}, nil, nil, &api.AuthenticateGoogleRequest{Account: &api.AccountGoogle{Token: tok}})
			return out != nil, err
		},
		"google link": func(tok string) (bool, error) {
			out, err := BeforeLinkGoogle(ctxWithUser("user_1"), noopLogger{}, nil, nil, &api.LinkGoogleRequest{Account: &api.AccountGoogle{Token: tok}})
			return out != nil, err
		},
		"apple sign-in": func(tok string) (bool, error) {
			out, err := BeforeAuthenticateApple(context.Background(), noopLogger{}, nil, nil, &api.AuthenticateAppleRequest{Account: &api.AccountApple{Token: tok}})
			return out != nil, err
		},
		"apple link": func(tok string) (bool, error) {
			out, err := BeforeLinkApple(ctxWithUser("user_1"), noopLogger{}, nil, nil, &api.LinkAppleRequest{Account: &api.AccountApple{Token: tok}})
			return out != nil, err
		},
	}
	for name, hook := range hooks {
		t.Run(name, func(t *testing.T) {
			provider := strings.ToUpper(strings.Fields(name)[0])
			t.Setenv(provider+"_CLIENT_ID", testDesktopClientID)
			t.Setenv(provider+"_EXTRA_CLIENT_IDS", " "+testIOSClientID+" , ")
			for _, id := range []string{testDesktopClientID, testIOSClientID} {
				if passed, err := hook(tokenFor(id)); !passed || err != nil {
					t.Errorf("a token for %s: passed=%v err=%v, want it to pass", id, passed, err)
				}
			}
			for _, tok := range []string{tokenFor("other"), "x.y.z", "", unsignedToken(map[string]interface{}{"aud": ""})} {
				if passed, err := hook(tok); passed || errCode(err) != 16 {
					t.Errorf("token %.12q: passed=%v err=%v, want UNAUTHENTICATED", tok, passed, err)
				}
			}
			t.Setenv(provider+"_CLIENT_ID", "")
			t.Setenv(provider+"_EXTRA_CLIENT_IDS", "")
			if passed, err := hook(tokenFor(testDesktopClientID)); passed || errCode(err) != 16 {
				t.Errorf("no client id is configured: passed=%v err=%v, want UNAUTHENTICATED", passed, err)
			}
		})
	}
}

func TestGoogleAndAppleHooksTakeAnEmptyRequest(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", testDesktopClientID)
	t.Setenv("APPLE_CLIENT_ID", testDesktopClientID)
	if out, err := BeforeAuthenticateGoogle(context.Background(), noopLogger{}, nil, nil, &api.AuthenticateGoogleRequest{}); out != nil || errCode(err) != 16 {
		t.Errorf("google sign-in: %v %v", out, err)
	}
	if out, err := BeforeLinkGoogle(context.Background(), noopLogger{}, nil, nil, nil); out != nil || errCode(err) != 16 {
		t.Errorf("google link: %v %v", out, err)
	}
	if out, err := BeforeAuthenticateApple(context.Background(), noopLogger{}, nil, nil, &api.AuthenticateAppleRequest{}); out != nil || errCode(err) != 16 {
		t.Errorf("apple sign-in: %v %v", out, err)
	}
	if out, err := BeforeLinkApple(context.Background(), noopLogger{}, nil, nil, nil); out != nil || errCode(err) != 16 {
		t.Errorf("apple link: %v %v", out, err)
	}
}

// A wrong client id on the server refuses real users. The log must name the
// id that the token carries, or nobody can see why.
func TestRefusedTokenNamesItsAudienceInTheLog(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", testDesktopClientID)
	t.Setenv("GOOGLE_EXTRA_CLIENT_IDS", "")
	log := newSignInLog()
	token := unsignedToken(map[string]interface{}{"aud": testIOSClientID, "azp": testIOSClientID, "email": "person@example.com"})
	_, _ = BeforeAuthenticateGoogle(context.Background(), log, nil, nil, &api.AuthenticateGoogleRequest{Account: &api.AccountGoogle{Token: token}})
	all := strings.Join(*log.lines, "\n")
	if !strings.Contains(all, "warn ") || !strings.Contains(all, testIOSClientID) {
		t.Errorf("log = %q, want a warning with the audience", all)
	}
	if strings.Contains(all, "person@example.com") || strings.Contains(all, token) {
		t.Errorf("log = %q, it must not have the token or the email", all)
	}
}

// ---- Steam ----

func steamAnswer() url.Values {
	return url.Values{
		"state":                 {"n"},
		"openid.mode":           {"id_res"},
		"openid.claimed_id":     {"https://steamcommunity.com/openid/id/76561190000000001"},
		"openid.identity":       {"https://steamcommunity.com/openid/id/76561190000000001"},
		"openid.return_to":      {"http://127.0.0.1:29405/callback?state=n"},
		"openid.response_nonce": {"2026-12-25T00:00:00Zx"},
		"openid.signed":         {"signed,op_endpoint,claimed_id,identity,return_to,response_nonce,assoc_handle"},
		"openid.sig":            {"s="},
	}
}

func TestSteamIDFromOpenID(t *testing.T) {
	if id, err := steamIDFromOpenID(steamAnswer()); err != nil || id != "76561190000000001" {
		t.Fatalf("a normal answer: id=%q err=%v", id, err)
	}
	for name, change := range map[string]func(url.Values){
		"a field two times":         func(v url.Values) { v.Add("openid.claimed_id", "https://steamcommunity.com/openid/id/2") },
		"claimed id not signed":     func(v url.Values) { v.Set("openid.signed", "signed,op_endpoint,return_to,response_nonce") },
		"claimed id of other host":  func(v url.Values) { v.Set("openid.claimed_id", "https://example.com/openid/id/76561190000000001") },
		"claimed id with more path": func(v url.Values) { v.Set("openid.claimed_id", "https://steamcommunity.com/openid/id/1/2") },
		"claimed id is no number":   func(v url.Values) { v.Set("openid.claimed_id", "https://steamcommunity.com/openid/id/abc") },
		"no claimed id":             func(v url.Values) { v.Del("openid.claimed_id") },
		"no signature":              func(v url.Values) { v.Del("openid.sig") },
		"no mode":                   func(v url.Values) { v.Del("openid.mode") },
	} {
		t.Run(name, func(t *testing.T) {
			v := steamAnswer()
			change(v)
			if id, err := steamIDFromOpenID(v); err == nil || id != "" {
				t.Fatalf("id=%q err=%v, want a refusal", id, err)
			}
		})
	}
}

// ---- the log of sign-ins ----

func TestSignInLogLine(t *testing.T) {
	log := newSignInLog()
	logSignIn(ctxWithUser("user_1"), log, "google", &api.Session{Created: true, Token: "tok", RefreshToken: "ref"})
	logSignInLinked(ctxWithUser("user_1"), log, "discord")
	want := []string{"info sign-in: type=google user=user_1 created=true", "info sign-in linked: type=discord user=user_1"}
	if strings.Join(*log.lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines = %q, want %q", *log.lines, want)
	}
}

// ---- registration ----

// InitModule needs a full Nakama initializer, so this test reads the source.
func TestSignInHooksAreRegistered(t *testing.T) {
	mainSrc, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainSrc), "registerSignInHooks(initializer)") {
		t.Error("main.go does not call registerSignInHooks(initializer)")
	}
	raw, err := os.ReadFile("sign_in.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, call := range []string{"AuthenticateDevice", "AuthenticateEmail", "AuthenticateCustom", "LinkCustom", "AuthenticateGoogle", "LinkGoogle", "AuthenticateApple", "LinkApple"} {
		if !strings.Contains(src, "initializer.RegisterBefore"+call+"(Before"+call+")") {
			t.Errorf("no check before %s", call)
		}
	}
	for _, call := range []string{"AuthenticateDevice", "AuthenticateEmail", "AuthenticateCustom", "AuthenticateGoogle", "AuthenticateApple", "LinkDevice", "LinkEmail", "LinkCustom", "LinkGoogle", "LinkApple"} {
		if !strings.Contains(src, "initializer.RegisterAfter"+call+"(") {
			t.Errorf("no log line after %s", call)
		}
	}
	for _, call := range []string{
		"Authenticate", "Link", "Unlink",
		"AuthenticateFacebook", "AuthenticateFacebookInstantGame", "AuthenticateGameCenter", "AuthenticateSteam",
		"LinkFacebook", "LinkFacebookInstantGame", "LinkGameCenter", "LinkSteam",
		"UnlinkApple", "UnlinkCustom", "UnlinkDevice", "UnlinkEmail", "UnlinkFacebook", "UnlinkFacebookInstantGame", "UnlinkGameCenter", "UnlinkGoogle", "UnlinkSteam",
	} {
		if !strings.Contains(src, "initializer.RegisterBefore"+call+"(") || !strings.Contains(src, `("`+call+`")`) {
			t.Errorf("%s is not refused", call)
		}
	}
}
