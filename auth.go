package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/term"
)

// ecobee stopped issuing developer keys, so this signs in the way ecobee.com
// does: OAuth authorization code + PKCE against their Auth0 tenant, using the
// website's public client ID.
const (
	authBase     = "https://auth.ecobee.com"
	authClientID = "183eORFPlXyz9BbDZwqexHPBQoVjgadh"
	authRedirect = "https://www.ecobee.com/home/authCallback"
	authAudience = "https://prod.ecobee.com/api/v1"
	authScope    = "openid offline_access smartWrite piiWrite piiRead smartRead deleteGrants"
	loginHint    = "Ask the user to run `thermobee login` in their own terminal. Never ask for their ecobee password."
)

type tokens struct {
	Refresh string    `json:"refresh_token"`
	Access  string    `json:"access_token"`
	Expires time.Time `json:"expires"`
}

type authStore struct {
	http *http.Client
	base string
	dir  string
}

// configDir is ~/.config/thermobee on macOS and Linux, %AppData%\thermobee on Windows.
func configDir() (string, error) {
	if d := os.Getenv("THERMOBEE_HOME"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "thermobee"), nil
	}
	if runtime.GOOS == "windows" {
		d, err := os.UserConfigDir()
		return filepath.Join(d, "thermobee"), err
	}
	h, err := os.UserHomeDir()
	return filepath.Join(h, ".config", "thermobee"), err
}

func (s *authStore) path() string { return filepath.Join(s.dir, "tokens.json") }

func (s *authStore) load() (tokens, error) {
	var t tokens
	b, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return t, fail(exitAuth, "auth_required", "Not logged in.", loginHint)
	}
	if err != nil {
		return t, err
	}
	if json.Unmarshal(b, &t) != nil || t.Refresh == "" {
		return t, fail(exitAuth, "auth_required", "The saved login is unreadable.", loginHint)
	}
	return t, nil
}

func (s *authStore) save(t tokens) error { return writePrivate(s.path(), t) }

// writePrivate atomically writes JSON readable only by the current user.
func writePrivate(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// lock serializes token refreshes between processes. Refresh tokens can rotate,
// and two agents using the same one could invalidate the whole login.
func (s *authStore) lock() (func(), error) {
	path := filepath.Join(s.dir, "refresh.lock")
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) > 60*time.Second {
			os.Remove(path) // left behind by a killed process
			continue
		}
		if time.Now().After(deadline) {
			return nil, fail(exitFailure, "busy", "Another thermobee process is refreshing the login.", "Try again shortly.")
		}
	}
}

func (s *authStore) accessToken(rejected bool) (string, error) {
	seen, err := s.load()
	if err != nil {
		return "", err
	}
	fresh := func(t tokens) bool { return t.Access != "" && time.Until(t.Expires) > time.Minute }
	if !rejected && fresh(seen) {
		return seen.Access, nil
	}
	unlock, err := s.lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	t, err := s.load()
	if err != nil {
		return "", err
	}
	// Another process may have refreshed while this one waited.
	if fresh(t) && (!rejected || t.Access != seen.Access) {
		return t.Access, nil
	}
	t, err = s.exchange(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t.Refresh}}, t.Refresh)
	if err != nil {
		return "", err
	}
	return t.Access, s.save(t)
}

func (s *authStore) exchange(form url.Values, oldRefresh string) (tokens, error) {
	form.Set("client_id", authClientID)
	resp, err := s.http.PostForm(s.base+"/oauth/token", form)
	if err != nil {
		return tokens{}, fail(exitFailure, "network", "Could not reach ecobee's login service: "+err.Error(), "")
	}
	defer resp.Body.Close()
	var out struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
		Error   string `json:"error"`
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	if out.Error == "invalid_grant" {
		return tokens{}, fail(exitAuth, "auth_required", "The saved ecobee login has expired or been revoked.", loginHint)
	}
	if out.Refresh == "" {
		out.Refresh = oldRefresh
	}
	if resp.StatusCode != http.StatusOK || out.Access == "" || out.Refresh == "" {
		return tokens{}, fail(exitFailure, "login_failed",
			fmt.Sprintf("ecobee's login service returned HTTP %d %s", resp.StatusCode, out.Error), "")
	}
	return tokens{out.Refresh, out.Access, time.Now().Add(time.Duration(out.Expires) * time.Second)}, nil
}

// prompter asks the person at the terminal for a value.
type prompter func(label string, secret bool) (string, error)

func terminalPrompt() (prompter, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, fail(exitUsage, "needs_terminal", "login needs an interactive terminal.", loginHint)
	}
	in := bufio.NewReader(os.Stdin)
	return func(label string, secret bool) (string, error) {
		fmt.Fprint(os.Stderr, label+": ")
		if secret {
			b, err := term.ReadPassword(fd)
			fmt.Fprintln(os.Stderr)
			return string(b), err
		}
		line, err := in.ReadString('\n')
		return strings.TrimSpace(line), err
	}, nil
}

// login walks ecobee's hosted login pages: identifier, password, optional MFA.
func (s *authStore) login(ask prompter) error {
	jar, _ := cookiejar.New(nil)
	web := &http.Client{Timeout: s.http.Timeout, Transport: s.http.Transport, Jar: jar,
		// Stop before leaving the login host: the callback URL holds the code.
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if !strings.HasPrefix(r.URL.String(), s.base+"/") || len(via) > 10 {
				return http.ErrUseLastResponse
			}
			return nil
		}}
	step := func(resp *http.Response, err error) (*url.URL, int, error) {
		if err != nil {
			return nil, 0, fail(exitFailure, "network", "Could not reach ecobee's login page: "+err.Error(), "")
		}
		defer resp.Body.Close()
		if loc, err := resp.Location(); err == nil {
			return loc, resp.StatusCode, nil
		}
		return resp.Request.URL, resp.StatusCode, nil
	}

	seed := make([]byte, 48)
	if _, err := rand.Read(seed); err != nil {
		return err
	}
	verifier := base64.RawURLEncoding.EncodeToString(seed)
	sum := sha256.Sum256([]byte(verifier))
	at, code, err := step(web.Get(s.base + "/authorize?" + url.Values{
		"response_type": {"code"}, "client_id": {authClientID}, "redirect_uri": {authRedirect},
		"audience": {authAudience}, "scope": {authScope}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}.Encode()))
	if err != nil {
		return err
	}
	if at.Path != "/u/login/identifier" {
		return fail(exitFailure, "login_failed", fmt.Sprintf("ecobee's login page has changed (HTTP %d at %s).", code, at.Path),
			"Check for a newer thermobee release.")
	}

	email, err := ask("ecobee email", false)
	if err != nil {
		return err
	}
	password, err := ask("ecobee password", true)
	if err != nil {
		return err
	}
	post := func(form url.Values) error {
		form.Set("state", at.Query().Get("state"))
		at, code, err = step(web.PostForm(at.String(), form))
		return err
	}
	if err := post(url.Values{"username": {email}}); err != nil {
		return err
	}
	if at.Path != "/u/login/password" {
		return fail(exitAuth, "login_failed", "ecobee did not accept that email address.", "")
	}
	if err := post(url.Values{"username": {email}, "password": {password}}); err != nil {
		return err
	}
	if at.Path == "/u/login/password" {
		return fail(exitAuth, "login_failed", "ecobee rejected the password.", "")
	}
	if at.Path == "/u/mfa-otp-challenge" || at.Path == "/u/mfa-sms-challenge" {
		challenge := at.Path
		label := "Code from your authenticator app"
		if challenge == "/u/mfa-sms-challenge" {
			label = "Code ecobee sent you by SMS"
		}
		otp, err := ask(label, false)
		if err != nil {
			return err
		}
		if err := post(url.Values{"code": {otp}}); err != nil {
			return err
		}
		if at.Path == challenge {
			return fail(exitAuth, "login_failed", "ecobee rejected the verification code.", "")
		}
	}
	authCode := at.Query().Get("code")
	if authCode == "" {
		hint := "Log in at ecobee.com in a browser, accept any prompts, then try again."
		if strings.HasPrefix(at.Path, "/u/mfa-") {
			hint = "Only authenticator app and SMS verification are supported."
		}
		return fail(exitAuth, "login_failed", "ecobee needs an extra step that thermobee can't complete ("+at.Path+").", hint)
	}
	t, err := s.exchange(url.Values{"grant_type": {"authorization_code"}, "code": {authCode},
		"code_verifier": {verifier}, "redirect_uri": {authRedirect}}, "")
	if err != nil {
		return err
	}
	return s.save(t)
}
