package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/heroiclabs/nakama-common/api"
)

func TestDeviceIDForm(t *testing.T) {
	for id, want := range map[string]string{
		"0123456789abcdef0123456789abcdef":         "", // desktop
		"ios_0b5c2d1e-1111-4222-8333-444455556666": "", // iOS
		"0b5c2d1e-1111-4222-8333-444455556666":     "", // web lounge
		"lounge-1798217384-9f2c4e1a":               "", // web lounge, an old browser
		"lounge-1798217384-":                       "",
		"canary-0123456789abcdef0123456789abcdef":  "canary",
		"canary-1":                             "other",
		"other-1":                              "other",
		"":                                     "other",
		"0B5C2D1E-1111-4222-8333-444455556666": "other",
		"ios_0B5C2D1E-1111-4222-8333-444455556666":       "other",
		"0123456789abcdef0123456789abcdef0":              "other",
		"0123456789abcdef0123456789abcdef\n":             "other",
		"x-canary-0123456789abcdef0123456789abcdef":      "other",
		"lounge-1798217384-9f2c4e1a and some other text": "other",
	} {
		if got := deviceIDForm(id); got != want {
			t.Errorf("deviceIDForm(%q) = %q, want %q", id, got, want)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// providerAnswers puts an answer in front of every provider for one test.
func providerAnswers(t *testing.T, status int, body string, err error) {
	t.Helper()
	providerAnswersWith(t, func(*http.Request) (int, string, error) { return status, body, err })
}

// providerAnswersWith is providerAnswers with an answer for each request.
func providerAnswersWith(t *testing.T, answer func(*http.Request) (int, string, error)) {
	t.Helper()
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		status, body, err := answer(r)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
}

func TestSignInEvents(t *testing.T) {
	const user = "11111111-1111-4111-8111-111111111111"
	ctx := ctxWithUser(user)
	none := context.Background()
	log := testLogger()
	t.Setenv(googleClientIDEnv, testDesktopClientID)
	t.Setenv(appleClientIDEnv, testDesktopClientID)
	t.Setenv(discordClientIDEnv, "1")
	t.Setenv("STEAM_WEB_API_KEY", "")

	created := func(yes bool) *api.Session { return &api.Session{Created: yes} }
	device := func(id string, out *api.Session) {
		_ = AfterAuthenticateDevice(ctx, log, nil, nil, out, &api.AuthenticateDeviceRequest{Account: &api.AccountDevice{Id: id}})
	}
	custom := func(provider, token string) {
		_, _ = BeforeAuthenticateCustom(none, log, nil, nil, &api.AuthenticateCustomRequest{Account: &api.AccountCustom{Id: token, Vars: map[string]string{"provider": provider}}})
	}
	link := func(provider, token string) {
		_, _ = BeforeLinkCustom(ctx, log, nil, nil, &api.AccountCustom{Id: token, Vars: map[string]string{"provider": provider}})
	}
	otherApp := unsignedToken(map[string]interface{}{"aud": "another-app"})
	noNetwork := errors.New("connection refused")
	goodSteamAnswer := steamAnswer().Encode()

	for _, tc := range []struct {
		name   string
		status int
		body   string
		err    error
		do     func()
		want   []string
	}{
		{name: "new account", do: func() { logSignIn(ctx, log, "google", created(true)) }, want: []string{"new_account google " + user + " 1"}},
		{name: "known account", do: func() { logSignIn(ctx, log, "google", created(false)) }},
		{name: "new device account", do: func() { device("0123456789abcdef0123456789abcdef", created(true)) }, want: []string{"new_account device " + user + " 1"}},
		{name: "new device account with another id", do: func() { device("other-1", created(true)) },
			want: []string{"new_account device " + user + " 1", "odd_device other " + user + " 1"}},
		{name: "new account of the signup check", do: func() { device("canary-0123456789abcdef0123456789abcdef", created(true)) },
			want: []string{"new_account device " + user + " 1", "odd_device canary " + user + " 1"}},
		{name: "known account with another id", do: func() { device("other-1", created(false)) }},

		{name: "Google token of another app", do: func() {
			_, _ = BeforeAuthenticateGoogle(none, log, nil, nil, &api.AuthenticateGoogleRequest{Account: &api.AccountGoogle{Token: otherApp}})
		}, want: []string{"refused_sign_in AuthenticateGoogle  1"}},
		{name: "Google link with a token of another app", do: func() {
			_, _ = BeforeLinkGoogle(ctx, log, nil, nil, &api.LinkGoogleRequest{Account: &api.AccountGoogle{Token: otherApp}})
		}, want: []string{"refused_sign_in LinkGoogle " + user + " 1"}},
		{name: "Apple token of another app", do: func() {
			_, _ = BeforeAuthenticateApple(none, log, nil, nil, &api.AuthenticateAppleRequest{Account: &api.AccountApple{Token: otherApp}})
		}, want: []string{"refused_sign_in AuthenticateApple  1"}},
		{name: "unknown provider", do: func() { custom("evil-provider", "evil-token") }, want: []string{"refused_sign_in AuthenticateCustom  1"}},
		{name: "link with an unknown provider", do: func() { link("evil-provider", "evil-token") }, want: []string{"refused_sign_in LinkCustom " + user + " 1"}},

		{name: "Discord refuses", status: 401, do: func() { custom("discord", "evil-token") }, want: []string{"refused_sign_in AuthenticateCustom  1"}},
		{name: "Discord refuses a link", status: 401, do: func() { link("discord", "evil-token") }, want: []string{"refused_sign_in LinkCustom " + user + " 1"}},
		{name: "Discord is down", status: 503, do: func() { custom("discord", "evil-token") }, want: []string{"provider_down discord  1"}},
		{name: "Discord has too many calls", status: 429, do: func() { link("discord", "evil-token") }, want: []string{"provider_down discord  1"}},
		{name: "Discord cannot be reached", err: noNetwork, do: func() { custom("discord", "evil-token") }, want: []string{"provider_down discord  1"}},
		{name: "Discord accepts", status: 200, body: discordAnswer("1", "2"), do: func() { custom("discord", "t") }},
		{name: "Discord token of another app", status: 200, body: discordAnswer("3", "2"), do: func() { custom("discord", "evil-token") },
			want: []string{"refused_sign_in AuthenticateCustom  1"}},
		{name: "Discord link with a token of another app", status: 200, body: discordAnswer("3", "2"), do: func() { link("discord", "evil-token") },
			want: []string{"refused_sign_in LinkCustom " + user + " 1"}},
		{name: "Twitch refuses", status: 401, do: func() { custom("twitch", "evil-token") }, want: []string{"refused_sign_in AuthenticateCustom  1"}},
		{name: "Twitch gives no user", status: 200, body: `{"data":[]}`, do: func() { custom("twitch", "evil-token") }, want: []string{"refused_sign_in AuthenticateCustom  1"}},
		{name: "Twitch is down", status: 500, do: func() { link("twitch", "evil-token") }, want: []string{"provider_down twitch  1"}},
		{name: "Twitch cannot be reached", err: noNetwork, do: func() { custom("twitch", "evil-token") }, want: []string{"provider_down twitch  1"}},
		{name: "Steam refuses", status: 200, body: "ns:http://specs.openid.net/auth/2.0\nis_valid:false\n", do: func() { custom("steam", goodSteamAnswer) },
			want: []string{"refused_sign_in AuthenticateCustom  1"}},
		{name: "Steam answer is not complete", do: func() { link("steam", "evil=token") }, want: []string{"refused_sign_in LinkCustom " + user + " 1"}},
		{name: "Steam is down", status: 503, do: func() { custom("steam", goodSteamAnswer) }, want: []string{"provider_down steam  1"}},
		{name: "Steam cannot be reached", err: noNetwork, do: func() { link("steam", goodSteamAnswer) }, want: []string{"provider_down steam  1"}},
		{name: "Steam accepts", status: 200, body: "is_valid:true\n", do: func() { custom("steam", goodSteamAnswer) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			providerAnswers(t, tc.status, tc.body, tc.err)
			events := holdServiceEvents(t)
			tc.do()
			got := events()
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("events = %q, want %q", got, tc.want)
			}
			if strings.Contains(strings.Join(got, " "), "evil") {
				t.Errorf("an event has text of the caller: %q", got)
			}
		})
	}
}

// What leaves the install has neither the token nor the device id.
func TestSignInEventsHaveNoCallerText(t *testing.T) {
	r := newEventsReceiver(t)
	serviceEventSender = runServiceEvents(t, quickEvents(r.URL), newFakeGuestNk(), testLogger())
	t.Cleanup(func() { serviceEventSender = nil })
	providerAnswers(t, 401, "", nil)
	t.Setenv(discordClientIDEnv, "1")
	ctx := ctxWithUser("11111111-1111-4111-8111-111111111111")
	_ = AfterAuthenticateDevice(ctx, testLogger(), nil, nil, &api.Session{Created: true}, &api.AuthenticateDeviceRequest{Account: &api.AccountDevice{Id: "evil-device"}})
	_, _ = BeforeAuthenticateCustom(ctx, testLogger(), nil, nil, &api.AuthenticateCustomRequest{Account: &api.AccountCustom{Id: "evil-token", Vars: map[string]string{"provider": "discord"}}})
	eventually(t, "both events arrive", func() bool { return len(r.events("odd_device")) == 1 && len(r.events("refused_sign_in")) == 1 })
	for _, b := range r.batches() {
		if strings.Contains(b.raw, "evil") || strings.Contains(b.raw, "11111111") {
			t.Errorf("the body has text of the caller: %s", b.raw)
		}
	}
}
