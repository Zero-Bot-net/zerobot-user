package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Browser sign-in for the CLI, the way `gh auth login` works: OAuth 2.0
// Device Authorization Grant (RFC 8628) against the billing API.
//
//	zb login              starts a device code, opens the browser, polls
//	                      until the customer approves it, saves the zbt_
//	                      token (0600, ~/.config/zb/config.json) and, when
//	                      the box was ticked, creates and saves a panel key
//	zb login --no-browser print the URL and code only (SSH, remote boxes)
//	zb login --token zbt_ sign in with an existing token (CI/headless)

// sleep is time.Sleep in tests, so the poll loop does not wait for real.
var sleep = time.Sleep

type deviceCodeResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type deviceTokenResponse struct {
	AccessToken        string `json:"access_token"`
	TokenType          string `json:"token_type"`
	Scope              string `json:"scope"`
	TokenID            int    `json:"token_id"`
	Prefix             string `json:"prefix"`
	Name               string `json:"name"`
	PanelKeyRequested  bool   `json:"panel_key_requested"`
	PanelKey           string `json:"panel_key"`
	PanelKeyIdentifier string `json:"panel_key_identifier"`
	PanelKeyError      string `json:"panel_key_error"`
	PanelURL           string `json:"panelUrl"`
	User               struct {
		ID       int    `json:"id"`
		Email    string `json:"email"`
		Username string `json:"username"`
	} `json:"user"`
}

func cmdLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	noBrowser := fs.Bool("no-browser", false, "print the URL and code instead of opening a browser")
	name := fs.String("name", "", "name for the token (default: zb CLI · <hostname>)")
	token := fs.String("token", "", "sign in with an existing zbt_ token instead of the browser (CI/headless)")
	panelKey := fs.String("panel-key", "", "with --token: also save this ptlc_ game-panel key")
	panelURL := fs.String("panel-url", "", "with --token: the panel address for --panel-key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if strings.TrimSpace(*token) != "" {
		return manualLogin(cfg, *token, *panelKey, *panelURL)
	}
	return deviceLogin(cfg, *name, *noBrowser)
}

func defaultDeviceName(given string) string {
	if s := strings.TrimSpace(given); s != "" {
		if len(s) > 80 {
			s = s[:80]
		}
		return s
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "cli"
	}
	name := "zb CLI · " + host
	if len(name) > 80 {
		name = name[:80]
	}
	return name
}

func deviceLogin(cfg *Config, name string, noBrowser bool) error {
	name = defaultDeviceName(name)
	raw, _, err := do("POST", cfg.billingURL()+"/api/auth/device/code", "", map[string]any{"name": name}, nil, "")
	if err != nil {
		return fmt.Errorf("could not start the sign-in: %w", err)
	}
	var dc deviceCodeResponse
	if err := json.Unmarshal(raw, &dc); err != nil {
		return fmt.Errorf("the billing API answered with something unexpected: %w", err)
	}
	target := dc.VerificationURIComplete
	if target == "" {
		target = dc.VerificationURI + "?code=" + url.QueryEscape(dc.UserCode)
	}

	fmt.Fprintf(stderr, "! First copy your one-time code: %s\n", dc.UserCode)
	opened := false
	if !noBrowser {
		if safe, ok := verificationTarget(cfg.billingURL(), target); ok {
			opened = openBrowser(safe)
		}
	}
	if opened {
		fmt.Fprintf(stderr, "✓ Opening %s in your browser — approve the sign-in there\n", target)
	} else {
		fmt.Fprintf(stderr, "  Open this page and approve the sign-in:\n  %s\n", target)
	}
	fmt.Fprintln(stderr, "  Waiting for approval…")

	interval := time.Duration(dc.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ttl := time.Duration(dc.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	deadline := time.Now().Add(ttl)

	for {
		if time.Now().After(deadline) {
			return errors.New("the code expired before it was approved — run `zb login` again")
		}
		raw, _, err := do("POST", cfg.billingURL()+"/api/auth/device/token", "", map[string]any{"device_code": dc.DeviceCode}, nil, "")
		if err == nil {
			return finishDeviceLogin(cfg, raw, name)
		}
		switch apiErrorCode(err) {
		case "authorization_pending":
			sleep(interval)
		case "slow_down":
			interval += 5 * time.Second
			sleep(interval)
		case "access_denied":
			return errors.New("the sign-in was denied in the browser")
		case "expired_token":
			return errors.New("the code expired — run `zb login` again")
		default:
			return err
		}
	}
}

func finishDeviceLogin(cfg *Config, raw []byte, sentName string) error {
	var tr deviceTokenResponse
	if err := json.Unmarshal(raw, &tr); err != nil {
		return fmt.Errorf("the billing API answered with something unexpected: %w", err)
	}
	if tr.AccessToken == "" {
		return errors.New("the billing API approved the sign-in but sent no token")
	}
	if tr.Name == "" {
		tr.Name = sentName
	}
	cfg.BillingURL = cfg.billingURL()
	cfg.BillingToken = tr.AccessToken
	cfg.TokenID = tr.TokenID
	cfg.TokenPrefix = tr.Prefix
	cfg.TokenScope = tr.Scope
	cfg.TokenName = tr.Name
	cfg.UserEmail = tr.User.Email
	if tr.PanelURL != "" && strings.TrimSpace(os.Getenv("ZB_PANEL_URL")) == "" {
		cfg.PanelURL = strings.TrimRight(tr.PanelURL, "/")
	}
	// The panel key, when the browser asked for one, is minted by the
	// billing server on this approval and returned once here. The CLI never
	// calls the session-only panel-key endpoint with the new zbt_ token.
	if tr.PanelKey != "" {
		cfg.PanelKey = tr.PanelKey
		cfg.PanelKeyID = tr.PanelKeyIdentifier
		if cfg.PanelKeyID == "" && len(tr.PanelKey) >= 16 {
			cfg.PanelKeyID = tr.PanelKey[:16]
		}
	}
	if err := saveConfig(cfg); err != nil {
		return fmt.Errorf("signed in, but could not save the config: %w", err)
	}

	scopeLabel := "read-only"
	if tr.Scope == "full" {
		scopeLabel = "full access"
	}
	fmt.Fprintf(stderr, "✓ Logged in as %s (%s token · %s)\n", tr.User.Email, scopeLabel, tr.Name)

	if tr.PanelKeyRequested {
		switch {
		case tr.PanelKey != "":
			fmt.Fprintf(stderr, "✓ Panel API key ready (%s)\n", cfg.PanelKeyID)
		case tr.PanelKeyError != "":
			fmt.Fprintf(stderr, "! Signed in to billing, but the panel API key was not created: %s\n", tr.PanelKeyError)
			fmt.Fprintln(stderr, "  Create one in the panel and save it with `zb panel link --key ptlc_...`.")
		default:
			fmt.Fprintln(stderr, "! Signed in to billing, but the panel API key was not created.")
			fmt.Fprintln(stderr, "  Create one in the panel and save it with `zb panel link --key ptlc_...`.")
		}
	}
	return nil
}

func manualLogin(cfg *Config, token, panelKey, panelURL string) error {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, "zbt_") {
		return errors.New("that does not look like a zb token (a personal API token starts with zbt_)")
	}
	// Verify the pasted token itself (not an env token that may already be
	// set), then save it.
	raw, err := billingCallToken(cfg, token, "GET", "/api/auth/me", nil)
	if err != nil {
		return fmt.Errorf("the billing API did not accept that token: %w", err)
	}
	cfg.BillingToken = token
	var me struct {
		Email    string `json:"email"`
		Username string `json:"username"`
	}
	_ = json.Unmarshal(raw, &me)
	cfg.UserEmail = me.Email
	cfg.TokenPrefix = ""
	if len(token) >= 10 {
		cfg.TokenPrefix = token[:10]
	}
	// A pasted token does not say which scope it has; `zb auth status` shows
	// that it is not recorded. The server enforces the real scope either way.
	cfg.TokenScope = ""
	if strings.TrimSpace(panelURL) != "" {
		cfg.PanelURL = strings.TrimRight(strings.TrimSpace(panelURL), "/")
	}
	if err := saveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "✓ Saved token for %s (prefix %s)\n", me.Email, cfg.TokenPrefix)

	if strings.TrimSpace(panelKey) != "" {
		key := strings.TrimSpace(panelKey)
		if _, err := panelCallKey(cfg, key, "GET", "/api/client/account", nil); err != nil {
			return fmt.Errorf("the panel did not accept that key: %w", err)
		}
		cfg.PanelKey = key
		cfg.PanelKeyID = key
		if len(cfg.PanelKeyID) > 16 {
			cfg.PanelKeyID = cfg.PanelKeyID[:16]
		}
		if err := saveConfig(cfg); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "✓ Panel key saved (%s)\n", cfg.PanelKeyID)
	}
	return nil
}

// verificationTarget checks that the URL the billing API returned is an
// http(s) URL on the same host as the billing API itself, so a wrong or
// hostile endpoint cannot hand a file:// URL or an option-like string to the
// desktop opener.
func verificationTarget(billingURL, target string) (string, bool) {
	bu, err := url.Parse(billingURL)
	if err != nil || bu.Host == "" {
		return "", false
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Host, bu.Host) {
		return "", false
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return "", false
	}
	return u.String(), true
}

// openBrowser opens url in the desktop browser, if there is one. Returns
// false when no browser could be started, so the caller prints the URL.
func openBrowser(target string) bool {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	target = u.String()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return false
		}
		cmd = exec.Command("xdg-open", target)
	}
	if err := cmd.Start(); err != nil {
		return false
	}
	go func() { _ = cmd.Wait() }()
	return true
}

func cmdAuth(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: zb auth status | zb auth logout")
	}
	switch args[0] {
	case "status":
		return authStatus()
	case "logout":
		return authLogout()
	default:
		return fmt.Errorf("unknown auth command %q (try: zb auth status | zb auth logout)", args[0])
	}
}

func authStatus() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	tok := cfg.billingToken()
	out := map[string]any{
		"loggedIn":   tok != "",
		"billingUrl": cfg.billingURL(),
		"panelUrl":   cfg.panelURL(),
		"configPath": configPath(),
		"panelKey":   cfg.panelKey() != "",
	}
	if tok != "" {
		if os.Getenv("ZB_BILLING_TOKEN") != "" {
			// The env token decides who we are; the config file's identity
			// fields belong to another (maybe different) account.
			out["fromEnv"] = "ZB_BILLING_TOKEN"
		} else {
			out["email"] = cfg.UserEmail
			out["tokenPrefix"] = cfg.TokenPrefix
			out["scope"] = cfg.TokenScope
			out["tokenId"] = cfg.TokenID
			out["tokenName"] = cfg.TokenName
		}
	}
	if cfg.PanelKeyID != "" {
		out["panelKeyIdentifier"] = cfg.PanelKeyID
	}
	if os.Getenv("ZB_PANEL_KEY") != "" {
		out["panelKeyFromEnv"] = true
	}
	return printJSON(out)
}

func authLogout() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	tok := cfg.billingToken()
	revoked := false
	if tok != "" {
		if cfg.TokenID > 0 {
			if _, err := billingCall(cfg, "DELETE", fmt.Sprintf("/api/auth/tokens/%d", cfg.TokenID), nil); err != nil {
				fmt.Fprintf(stderr, "! Could not revoke the token on the server: %v\n", err)
			} else {
				revoked = true
			}
		} else {
			fmt.Fprintln(stderr, "! This token's id is not on this machine: revoke it in Settings → Security → API Tokens")
		}
	}
	cfg.BillingToken = ""
	cfg.TokenID = 0
	cfg.TokenPrefix = ""
	cfg.TokenScope = ""
	cfg.TokenName = ""
	cfg.UserEmail = ""
	if err := saveConfig(cfg); err != nil {
		return err
	}
	if os.Getenv("ZB_BILLING_TOKEN") != "" {
		fmt.Fprintln(stderr, "! ZB_BILLING_TOKEN is set in the environment and still applies")
	}
	return printJSON(map[string]any{"loggedOut": true, "revokedOnServer": revoked})
}
