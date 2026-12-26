package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/heroiclabs/nakama-common/api"
	"github.com/heroiclabs/nakama-common/runtime"
)

// The checks of a sign-in and of a link of a sign-in to an account
// (specs/04-BACKEND.md section 7).
//
// A client signs in with a device id, an email, Google, Apple, or a custom
// sign-in that names its provider: Discord, Twitch or Steam (auth.go). These
// hooks refuse every other way. For Google and Apple, Nakama checks that the
// provider made the token. It does not check for which app. That check is
// here. For Discord the check is in auth.go.

// Client ids of the apps whose Google, Apple and Discord tokens the server
// takes. The first variable of Google and Apple holds one id. The second holds
// more, with commas between them: the iOS app has its own id with both
// providers. All our apps have the same Discord id.
const (
	googleClientIDEnv       = "GOOGLE_CLIENT_ID"
	googleExtraClientIDsEnv = "GOOGLE_EXTRA_CLIENT_IDS"
	appleClientIDEnv        = "APPLE_CLIENT_ID"
	appleExtraClientIDsEnv  = "APPLE_EXTRA_CLIENT_IDS"
	discordClientIDEnv      = "DISCORD_CLIENT_ID"
)

// maxProviderTokenBytes is far above the size of a Google or Apple id token.
const maxProviderTokenBytes = 16 * 1024

var (
	errSignInRefused = runtime.NewError("this sign-in is not available", 7)
	errGoogleToken   = runtime.NewError("Invalid Google token", 16)
	errAppleToken    = runtime.NewError("Invalid Apple token", 16)
)

// ---------------------------------------------------------------------------
// Google and Apple
// ---------------------------------------------------------------------------

// clientIDsFrom reads the client ids of one provider from the environment.
func clientIDsFrom(oneEnv, moreEnv string) []string {
	var ids []string
	for _, id := range append([]string{os.Getenv(oneEnv)}, strings.Split(os.Getenv(moreEnv), ",")...) {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// checkTokenAudience returns an error when an id token was not made for one
// of the allowed client ids. It reads the claims and does not check the
// signature: Nakama does that after the hook, on the same token.
func checkTokenAudience(token string, allowed []string) error {
	if len(allowed) == 0 {
		return errors.New("no client id is configured")
	}
	if len(token) > maxProviderTokenBytes {
		return errors.New("the token is too long")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("not an id token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("not an id token")
	}
	var claims map[string]interface{}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return errors.New("not an id token")
	}
	isAllowed := func(claim interface{}) bool {
		id, ok := claim.(string)
		if !ok || id == "" {
			return false
		}
		for _, a := range allowed {
			if id == a {
				return true
			}
		}
		return false
	}
	if aud := claims["aud"]; !isAllowed(aud) {
		return fmt.Errorf("the token is for another app: aud=%.100q", fmt.Sprint(aud))
	}
	// Google names the app that asked for the token in azp. Apple has no azp.
	if azp, found := claims["azp"]; found && !isAllowed(azp) {
		return fmt.Errorf("another app asked for the token: azp=%.100q", fmt.Sprint(azp))
	}
	return nil
}

// checkProviderToken checks one Google or Apple token and logs a refusal. The
// line has the client id of the token, which is public, and not the token.
func checkProviderToken(ctx context.Context, logger runtime.Logger, call, token string, allowed []string, refusal error) error {
	if err := checkTokenAudience(token, allowed); err != nil {
		logger.Warn("sign-in refused: call=%s caller=%s: %v", call, builtinCaller(ctx), err)
		noteEvent("refused_sign_in", call, builtinCaller(ctx))
		return refusal
	}
	return nil
}

func BeforeAuthenticateGoogle(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.AuthenticateGoogleRequest) (*api.AuthenticateGoogleRequest, error) {
	if err := checkProviderToken(ctx, logger, "AuthenticateGoogle", in.GetAccount().GetToken(), clientIDsFrom(googleClientIDEnv, googleExtraClientIDsEnv), errGoogleToken); err != nil {
		return nil, err
	}
	in.Create = createInPause(in.GetCreate())
	return in, nil
}

func BeforeLinkGoogle(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.LinkGoogleRequest) (*api.LinkGoogleRequest, error) {
	if err := checkProviderToken(ctx, logger, "LinkGoogle", in.GetAccount().GetToken(), clientIDsFrom(googleClientIDEnv, googleExtraClientIDsEnv), errGoogleToken); err != nil {
		return nil, err
	}
	return in, nil
}

func BeforeAuthenticateApple(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.AuthenticateAppleRequest) (*api.AuthenticateAppleRequest, error) {
	if err := checkProviderToken(ctx, logger, "AuthenticateApple", in.GetAccount().GetToken(), clientIDsFrom(appleClientIDEnv, appleExtraClientIDsEnv), errAppleToken); err != nil {
		return nil, err
	}
	in.Create = createInPause(in.GetCreate())
	return in, nil
}

func BeforeLinkApple(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in *api.LinkAppleRequest) (*api.LinkAppleRequest, error) {
	if err := checkProviderToken(ctx, logger, "LinkApple", in.GetAccount().GetToken(), clientIDsFrom(appleClientIDEnv, appleExtraClientIDsEnv), errAppleToken); err != nil {
		return nil, err
	}
	return in, nil
}

// ---------------------------------------------------------------------------
// Steam
// ---------------------------------------------------------------------------

var steamClaimedID = regexp.MustCompile(`^https?://steamcommunity\.com/openid/id/([0-9]{1,20})$`)

// steamIDFromOpenID reads the Steam id from the answer of a Steam sign-in.
// Steam says later if the signature is right. That says nothing about a field
// that the signature does not cover, or about which of two values of one
// field it read. An answer of that kind is refused.
func steamIDFromOpenID(values url.Values) (string, error) {
	for key, v := range values {
		if strings.HasPrefix(key, "openid.") && len(v) != 1 {
			return "", fmt.Errorf("openid field %.40q is there %d times", key, len(v))
		}
	}
	if values.Get("openid.mode") == "" || values.Get("openid.claimed_id") == "" || values.Get("openid.sig") == "" {
		return "", errors.New("incomplete openid response")
	}
	signed := false
	for _, field := range strings.Split(values.Get("openid.signed"), ",") {
		signed = signed || field == "claimed_id"
	}
	if !signed {
		return "", errors.New("the openid signature does not cover claimed_id")
	}
	match := steamClaimedID.FindStringSubmatch(values.Get("openid.claimed_id"))
	if match == nil {
		return "", errors.New("malformed claimed_id")
	}
	return match[1], nil
}

// ---------------------------------------------------------------------------
// The log of sign-ins
// ---------------------------------------------------------------------------

// logSignIn writes one line for each sign-in that Nakama accepted: the way,
// the account and if the account is new.
func logSignIn(ctx context.Context, logger runtime.Logger, kind string, out *api.Session) {
	logger.Info("sign-in: type=%s user=%s created=%t", kind, builtinCaller(ctx), out.GetCreated())
	if out.GetCreated() {
		noteEvent("new_account", kind, builtinCaller(ctx))
		accountCalls.watch(builtinCaller(ctx))
	}
}

// The device ids that our apps make: 32 hex characters (desktop), ios_ and a
// UUID (iOS), a UUID or lounge- and a time (web lounge).
var (
	appDeviceID    = regexp.MustCompile(`^(?:[0-9a-f]{32}|(?:ios_)?[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|lounge-[0-9]+-[0-9a-f]*)$`)
	canaryDeviceID = regexp.MustCompile(`^canary-[0-9a-f]{32}$`)
)

// deviceIDForm says who made a device id: "" for one of our apps, "canary"
// for the signup check (tools/canary), "other" for the rest.
func deviceIDForm(id string) string {
	switch {
	case appDeviceID.MatchString(id):
		return ""
	case canaryDeviceID.MatchString(id):
		return "canary"
	default:
		return "other"
	}
}

// AfterAuthenticateDevice logs a sign-in with a device id. The id of a new
// account stays out of the log and out of the event.
func AfterAuthenticateDevice(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, out *api.Session, in *api.AuthenticateDeviceRequest) error {
	logSignIn(ctx, logger, "device", out)
	if out.GetCreated() {
		if form := deviceIDForm(in.GetAccount().GetId()); form != "" {
			noteEvent("odd_device", form, builtinCaller(ctx))
		}
	}
	return nil
}

// logSignInLinked writes one line for each sign-in added to an account.
func logSignInLinked(ctx context.Context, logger runtime.Logger, kind string) {
	logger.Info("sign-in linked: type=%s user=%s", kind, builtinCaller(ctx))
}

// customProvider names the provider of a custom sign-in for the log. The
// before hook let the request through, so it is one of the three.
func customProvider(account *api.AccountCustom) string { return account.GetVars()["provider"] }

func afterSignIn[T any](kind func(T) string) func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, *api.Session, T) error {
	return func(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, out *api.Session, in T) error {
		logSignIn(ctx, logger, kind(in), out)
		return nil
	}
}

func afterLink[T any](kind func(T) string) func(context.Context, runtime.Logger, *sql.DB, runtime.NakamaModule, T) error {
	return func(ctx context.Context, logger runtime.Logger, db *sql.DB, nk runtime.NakamaModule, in T) error {
		logSignInLinked(ctx, logger, kind(in))
		return nil
	}
}

func always[T any](kind string) func(T) string { return func(T) string { return kind } }

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

// registerSignInHooks registers every sign-in hook.
func registerSignInHooks(initializer runtime.Initializer) error {
	steps := []func() error{
		// The sign-ins that a client uses, each with its check. A pause of
		// new accounts works in all five (account_guard.go).
		func() error { return initializer.RegisterBeforeAuthenticateDevice(BeforeAuthenticateDevice) },
		func() error { return initializer.RegisterBeforeAuthenticateEmail(BeforeAuthenticateEmail) },
		func() error { return initializer.RegisterBeforeAuthenticateCustom(BeforeAuthenticateCustom) },
		func() error { return initializer.RegisterBeforeLinkCustom(BeforeLinkCustom) },
		func() error { return initializer.RegisterBeforeAuthenticateGoogle(BeforeAuthenticateGoogle) },
		func() error { return initializer.RegisterBeforeLinkGoogle(BeforeLinkGoogle) },
		func() error { return initializer.RegisterBeforeAuthenticateApple(BeforeAuthenticateApple) },
		func() error { return initializer.RegisterBeforeLinkApple(BeforeLinkApple) },

		// One log line for each sign-in and each link.
		func() error { return initializer.RegisterAfterAuthenticateDevice(AfterAuthenticateDevice) },
		func() error { return initializer.RegisterAfterAuthenticateEmail(AfterAuthenticateEmail) },
		func() error {
			return initializer.RegisterAfterAuthenticateCustom(afterSignIn(func(in *api.AuthenticateCustomRequest) string { return customProvider(in.GetAccount()) }))
		},
		func() error {
			return initializer.RegisterAfterAuthenticateGoogle(afterSignIn(always[*api.AuthenticateGoogleRequest]("google")))
		},
		func() error {
			return initializer.RegisterAfterAuthenticateApple(afterSignIn(always[*api.AuthenticateAppleRequest]("apple")))
		},
		func() error {
			return initializer.RegisterAfterLinkDevice(afterLink(always[*api.AccountDevice]("device")))
		},
		func() error { return initializer.RegisterAfterLinkEmail(afterLink(always[*api.AccountEmail]("email"))) },
		func() error { return initializer.RegisterAfterLinkCustom(afterLink(customProvider)) },
		func() error {
			return initializer.RegisterAfterLinkGoogle(afterLink(always[*api.LinkGoogleRequest]("google")))
		},
		func() error {
			return initializer.RegisterAfterLinkApple(afterLink(always[*api.LinkAppleRequest]("apple")))
		},

		// The three calls that take the name of the provider as text. Each
		// provider that m3llo uses has a call of its own, with its check.
		func() error {
			return initializer.RegisterBeforeAuthenticate(refuseBuiltinCall[*api.AuthenticateRequest]("Authenticate"))
		},
		func() error {
			return initializer.RegisterBeforeLink(refuseBuiltinCall[*api.AccountProvider]("Link"))
		},
		func() error {
			return initializer.RegisterBeforeUnlink(refuseBuiltinCall[*api.AccountProvider]("Unlink"))
		},

		// The sign-ins that no client uses. Steam has a custom sign-in.
		func() error {
			return initializer.RegisterBeforeAuthenticateFacebook(refuseBuiltinCall[*api.AuthenticateFacebookRequest]("AuthenticateFacebook"))
		},
		func() error {
			return initializer.RegisterBeforeAuthenticateFacebookInstantGame(refuseBuiltinCall[*api.AuthenticateFacebookInstantGameRequest]("AuthenticateFacebookInstantGame"))
		},
		func() error {
			return initializer.RegisterBeforeAuthenticateGameCenter(refuseBuiltinCall[*api.AuthenticateGameCenterRequest]("AuthenticateGameCenter"))
		},
		func() error {
			return initializer.RegisterBeforeAuthenticateSteam(refuseBuiltinCall[*api.AuthenticateSteamRequest]("AuthenticateSteam"))
		},
		func() error {
			return initializer.RegisterBeforeLinkFacebook(refuseBuiltinCall[*api.LinkFacebookRequest]("LinkFacebook"))
		},
		func() error {
			return initializer.RegisterBeforeLinkFacebookInstantGame(refuseBuiltinCall[*api.AccountFacebookInstantGame]("LinkFacebookInstantGame"))
		},
		func() error {
			return initializer.RegisterBeforeLinkGameCenter(refuseBuiltinCall[*api.AccountGameCenter]("LinkGameCenter"))
		},
		func() error {
			return initializer.RegisterBeforeLinkSteam(refuseBuiltinCall[*api.LinkSteamRequest]("LinkSteam"))
		},

		// No client removes a sign-in from an account.
		func() error {
			return initializer.RegisterBeforeUnlinkApple(refuseBuiltinCall[*api.AccountApple]("UnlinkApple"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkCustom(refuseBuiltinCall[*api.AccountCustom]("UnlinkCustom"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkDevice(refuseBuiltinCall[*api.AccountDevice]("UnlinkDevice"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkEmail(refuseBuiltinCall[*api.AccountEmail]("UnlinkEmail"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkFacebook(refuseBuiltinCall[*api.AccountFacebook]("UnlinkFacebook"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkFacebookInstantGame(refuseBuiltinCall[*api.AccountFacebookInstantGame]("UnlinkFacebookInstantGame"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkGameCenter(refuseBuiltinCall[*api.AccountGameCenter]("UnlinkGameCenter"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkGoogle(refuseBuiltinCall[*api.AccountGoogle]("UnlinkGoogle"))
		},
		func() error {
			return initializer.RegisterBeforeUnlinkSteam(refuseBuiltinCall[*api.AccountSteam]("UnlinkSteam"))
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}
