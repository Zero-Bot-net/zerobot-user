package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultBillingURL = "https://zero-bot.net"
	defaultPanelURL   = "https://panel.zero-bot.net"
)

// Config is what `zb login` (or `zb panel link`) saves on this machine:
// ~/.config/zb/config.json, mode 0600, outside any repository. Environment
// variables win over the file, so CI and agents can pass credentials without
// writing anything:
//
//	ZB_BILLING_TOKEN  a zbt_ personal API token
//	ZB_PANEL_KEY      a ptlc_ game-panel client API key
//	ZB_BILLING_URL    default https://zero-bot.net
//	ZB_PANEL_URL      default https://panel.zero-bot.net
//	ZB_CONFIG         path to the config file (tests, unusual setups)
type Config struct {
	BillingURL   string `json:"billingUrl,omitempty"`
	PanelURL     string `json:"panelUrl,omitempty"`
	BillingToken string `json:"billingToken,omitempty"`
	TokenID      int    `json:"tokenId,omitempty"`
	TokenPrefix  string `json:"tokenPrefix,omitempty"`
	TokenScope   string `json:"tokenScope,omitempty"`
	TokenName    string `json:"tokenName,omitempty"`
	UserEmail    string `json:"userEmail,omitempty"`
	PanelKey     string `json:"panelKey,omitempty"`
	PanelKeyID   string `json:"panelKeyIdentifier,omitempty"`
}

func configPath() string {
	if p := os.Getenv("ZB_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "zb", "config.json")
}

// loadConfig reads the config file; a missing file is an empty config, not an
// error (the user may be driving everything through environment variables).
func loadConfig() (*Config, error) {
	path := configPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Config{}, nil
		}
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("could not parse " + path + ": " + err.Error())
	}
	return &c, nil
}

// saveConfig writes the config file mode 0600 (directory 0700), creating it
// if needed. It writes a fresh temp file in the same directory (O_EXCL, mode
// 0600, random name) and renames it, so a crash never leaves a half-written
// config and two `zb` processes cannot corrupt the file or follow a symlink.
func saveConfig(c *Config) error {
	path := configPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // harmless after a successful rename
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *Config) billingURL() string {
	if v := strings.TrimSpace(os.Getenv("ZB_BILLING_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if c.BillingURL != "" {
		return strings.TrimRight(c.BillingURL, "/")
	}
	return defaultBillingURL
}

func (c *Config) panelURL() string {
	if v := strings.TrimSpace(os.Getenv("ZB_PANEL_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if c.PanelURL != "" {
		return strings.TrimRight(c.PanelURL, "/")
	}
	return defaultPanelURL
}

func (c *Config) billingToken() string {
	if v := strings.TrimSpace(os.Getenv("ZB_BILLING_TOKEN")); v != "" {
		return v
	}
	return c.BillingToken
}

func (c *Config) panelKey() string {
	if v := strings.TrimSpace(os.Getenv("ZB_PANEL_KEY")); v != "" {
		return v
	}
	return c.PanelKey
}
