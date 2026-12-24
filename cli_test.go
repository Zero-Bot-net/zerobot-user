package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedReq struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   string
}

type fakeAPI struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	reqs     []recordedReq
	handlers map[string]func(w http.ResponseWriter, r *http.Request, body string)
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{t: t, handlers: map[string]func(http.ResponseWriter, *http.Request, string){}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, recordedReq{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  r.URL.RawQuery,
			Auth:   r.Header.Get("Authorization"),
			Body:   string(body),
		})
		f.mu.Unlock()
		key := r.Method + " " + r.URL.Path
		if h, ok := f.handlers[key]; ok {
			h(w, r, string(body))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"message":"no handler for ` + key + `"}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) on(method, path string, h func(w http.ResponseWriter, r *http.Request, body string)) {
	f.handlers[method+" "+path] = h
}

func (f *fakeAPI) json(method, path string, status int, body string) {
	f.on(method, path, func(w http.ResponseWriter, r *http.Request, _ string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func (f *fakeAPI) requests() []recordedReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedReq(nil), f.reqs...)
}

func (f *fakeAPI) find(method, path string) []recordedReq {
	var out []recordedReq
	for _, r := range f.requests() {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// setupCLI points zb at a temp config file and a fake API, capturing output
// and replacing sleep so the poll loop does not wait.
func setupCLI(t *testing.T, api *fakeAPI) (configFile string) {
	t.Helper()
	dir := t.TempDir()
	configFile = filepath.Join(dir, "zb", "config.json")
	t.Setenv("ZB_CONFIG", configFile)
	t.Setenv("ZB_BILLING_URL", api.srv.URL)
	t.Setenv("ZB_PANEL_URL", api.srv.URL)
	t.Setenv("ZB_BILLING_TOKEN", "")
	t.Setenv("ZB_PANEL_KEY", "")

	oldOut, oldErr, oldSleep := stdout, stderr, sleep
	t.Cleanup(func() { stdout, stderr, sleep = oldOut, oldErr, oldSleep })
	stdout = &bytes.Buffer{}
	stderr = &bytes.Buffer{}
	sleep = func(time.Duration) {}
	return configFile
}

func outText() string { return stdout.(*bytes.Buffer).String() }
func errText() string { return stderr.(*bytes.Buffer).String() }

func TestDeviceLoginCreatesPanelKeyAndSavesConfig(t *testing.T) {
	api := newFakeAPI(t)
	configFile := setupCLI(t, api)

	token := "zbt_device_minted_token_abcdefghijklmnop"
	panelToken := "ptlc_abcdefghijk0123456789abcdef0123456789abcdef"
	polls := 0
	api.json("POST", "/api/auth/device/code", 200, `{
		"device_code":"dev-secret","user_code":"ABCD-EFGH",
		"verification_uri":"https://zero-bot.net/device",
		"verification_uri_complete":"https://zero-bot.net/device?code=ABCD-EFGH",
		"expires_in":600,"interval":5}`)
	api.on("POST", "/api/auth/device/token", func(w http.ResponseWriter, r *http.Request, _ string) {
		polls++
		w.Header().Set("Content-Type", "application/json")
		if polls == 1 {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"authorization_pending","message":"Waiting for the sign-in to be approved in the browser."}`))
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{
			"access_token":"` + token + `","token_type":"bearer","scope":"read",
			"token_id":5,"prefix":"zbt_dev","name":"zb CLI · test",
			"panel_key_requested":true,"panel_key":"` + panelToken + `",
			"panel_key_identifier":"ptlc_abcdefghijk","panelUrl":"` + api.srv.URL + `",
			"user":{"id":3,"email":"ghost@example.test","username":"ghost"}}`))
	})

	code := run([]string{"login", "--no-browser", "--name", "zb CLI · test"})
	if code != 0 {
		t.Fatalf("zb login exit %d: %s", code, errText())
	}

	// The CLI told the customer the code and never printed the token.
	if !strings.Contains(errText(), "ABCD-EFGH") {
		t.Errorf("stderr did not show the user code: %s", errText())
	}
	if strings.Contains(errText()+outText(), token) || strings.Contains(errText()+outText(), panelToken) {
		t.Errorf("a secret was printed: %s / %s", errText(), outText())
	}
	if polls != 2 {
		t.Errorf("polled %d times, want 2", polls)
	}

	// The panel key arrived in the device-token approval; the CLI must not
	// call the session-only billing panel-key endpoints with its new token.
	if got := api.find("POST", "/api/auth/me/ptero/api-keys"); len(got) != 0 {
		t.Errorf("CLI called the billing panel-key endpoint: %+v", got)
	}
	if got := api.find("POST", "/api/auth/me/ptero/link"); len(got) != 0 {
		t.Errorf("CLI called the billing panel-link endpoint: %+v", got)
	}

	// Config saved, 0600, with the token and the panel key.
	info, err := os.Stat(configFile)
	if err != nil {
		t.Fatalf("config not saved: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("config mode = %o, want 600", info.Mode().Perm())
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BillingToken != token || cfg.PanelKey != panelToken || cfg.PanelKeyID != "ptlc_abcdefghijk" {
		t.Errorf("config = %+v", cfg)
	}
	if cfg.UserEmail != "ghost@example.test" || cfg.TokenScope != "read" || cfg.TokenID != 5 {
		t.Errorf("config = %+v", cfg)
	}
}

// When the server says it could not mint the panel key, the CLI still saves
// the billing login and tells the user how to fix the panel key later.
func TestDeviceLoginPanelKeyErrorWarns(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	token := "zbt_device_minted_token_abcdefghijklmnop"
	api.json("POST", "/api/auth/device/code", 200, `{
		"device_code":"dev-secret","user_code":"ABCD-EFGH",
		"verification_uri":"https://zero-bot.net/device",
		"verification_uri_complete":"https://zero-bot.net/device?code=ABCD-EFGH",
		"expires_in":600,"interval":5}`)
	api.json("POST", "/api/auth/device/token", 200, `{
		"access_token":"`+token+`","token_type":"bearer","scope":"read",
		"token_id":5,"prefix":"zbt_dev","name":"zb CLI · test",
		"panel_key_requested":true,"panel_key_error":"The panel key could not be created.",
		"user":{"id":3,"email":"ghost@example.test","username":"ghost"}}`)

	if code := run([]string{"login", "--no-browser", "--name", "zb CLI · test"}); code != 0 {
		t.Fatalf("login exit %d: %s", code, errText())
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BillingToken != token || cfg.PanelKey != "" {
		t.Errorf("config = %+v", cfg)
	}
	if !strings.Contains(errText(), "panel API key was not created") || !strings.Contains(errText(), "panel link --key") {
		t.Errorf("stderr did not explain the panel key failure: %s", errText())
	}
}

// `zb panel link` without --key must refuse: creating a panel key needs the
// browser sign-in (billing's panel-key endpoint is session-only).
func TestPanelLinkWithoutKeyExplainsBrowserSignIn(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{BillingURL: api.srv.URL, BillingToken: "zbt_link_token_1234567890"}); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"panel", "link"}); code != 1 {
		t.Fatalf("panel link without --key exit %d, want 1", code)
	}
	if !strings.Contains(errText(), "zb login") || !strings.Contains(errText(), "--key ptlc_") {
		t.Errorf("stderr = %s", errText())
	}
	if len(api.requests()) != 0 {
		t.Errorf("made requests: %+v", api.requests())
	}
}

func TestDeviceLoginDeniedAndManualToken(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)

	api.json("POST", "/api/auth/device/code", 200, `{"device_code":"d","user_code":"ABCD-EFGH","verification_uri":"https://x/device","expires_in":60,"interval":1}`)
	api.json("POST", "/api/auth/device/token", 400, `{"error":"access_denied","message":"The sign-in was denied in the browser."}`)
	if code := run([]string{"login", "--no-browser"}); code != 1 {
		t.Fatalf("denied login exit %d", code)
	}
	if !strings.Contains(errText(), "denied") {
		t.Errorf("stderr = %s", errText())
	}

	// --token signs in without the device flow.
	api.json("GET", "/api/auth/me", 200, `{"id":3,"email":"manual@example.test","username":"manual"}`)
	if code := run([]string{"login", "--token", "zbt_manual_token_1234567890"}); code != 0 {
		t.Fatalf("manual login exit %d: %s", code, errText())
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BillingToken != "zbt_manual_token_1234567890" || cfg.UserEmail != "manual@example.test" {
		t.Errorf("config = %+v", cfg)
	}
	if len(api.find("POST", "/api/auth/device/code")) != 1 {
		t.Errorf("manual login started a device flow")
	}

	// Not a zb token: refused before any request.
	before := len(api.requests())
	if code := run([]string{"login", "--token", "ptlc_nope"}); code != 1 {
		t.Fatalf("bad token exit %d", code)
	}
	if len(api.requests()) != before {
		t.Errorf("a bad token was sent to the API")
	}
}

func TestAuthStatusAndLogout(t *testing.T) {
	api := newFakeAPI(t)
	configFile := setupCLI(t, api)

	cfg := &Config{
		BillingURL:   api.srv.URL,
		PanelURL:     api.srv.URL,
		BillingToken: "zbt_status_token_1234567890",
		TokenID:      9,
		TokenPrefix:  "zbt_status",
		TokenScope:   "full",
		TokenName:    "zb CLI · test",
		UserEmail:    "status@example.test",
		PanelKey:     "ptlc_abcdefghijk0123456789abcdef0123456789abcdef",
		PanelKeyID:   "ptlc_abcdefghijk",
	}
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	if code := run([]string{"auth", "status"}); code != 0 {
		t.Fatalf("auth status exit %d: %s", code, errText())
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(outText()), &status); err != nil {
		t.Fatalf("status output is not JSON: %v (%s)", err, outText())
	}
	if status["loggedIn"] != true || status["email"] != "status@example.test" || status["scope"] != "full" || status["panelKey"] != true {
		t.Errorf("status = %v", status)
	}
	if strings.Contains(outText(), cfg.BillingToken) || strings.Contains(outText(), cfg.PanelKey) {
		t.Errorf("status leaks a secret: %s", outText())
	}

	api.json("DELETE", "/api/auth/tokens/9", 200, `{"message":"API token revoked"}`)
	if code := run([]string{"auth", "logout"}); code != 0 {
		t.Fatalf("auth logout exit %d: %s", code, errText())
	}
	if len(api.find("DELETE", "/api/auth/tokens/9")) != 1 {
		t.Errorf("the token was not revoked on the server")
	}
	after, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if after.BillingToken != "" || after.TokenID != 0 || after.UserEmail != "" {
		t.Errorf("billing token still in config: %+v", after)
	}
	if after.PanelKey == "" {
		t.Errorf("auth logout removed the panel key too")
	}
	_ = configFile
}

func TestPanelCommands(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{
		BillingURL: api.srv.URL, PanelURL: api.srv.URL,
		BillingToken: "zbt_panel_cmd_token_1234567890",
		PanelKey:     "ptlc_abcdefghijk0123456789abcdef0123456789abcdef",
		PanelKeyID:   "ptlc_abcdefghijk",
	}); err != nil {
		t.Fatal(err)
	}
	keyAuth := "Bearer ptlc_abcdefghijk0123456789abcdef0123456789abcdef"

	api.json("GET", "/api/client", 200, `{"object":"list","data":[{"object":"server","attributes":{"identifier":"srv1","name":"bot"}}]}`)
	api.json("GET", "/api/client/servers/srv1", 200, `{"object":"server","attributes":{"identifier":"srv1"}}`)
	api.json("GET", "/api/client/servers/srv1/files/list", 200, `{"object":"list","data":[]}`)
	api.json("GET", "/api/client/servers/srv1/files/contents", 200, `hello file`)
	api.json("POST", "/api/client/servers/srv1/files/write", 204, ``)
	api.json("POST", "/api/client/servers/srv1/files/delete", 204, ``)
	api.json("POST", "/api/client/servers/srv1/power", 204, ``)
	api.json("POST", "/api/client/servers/srv1/command", 204, ``)
	api.json("GET", "/api/client/servers/srv1/resources", 200, `{"object":"stats","attributes":{"current_state":"running"}}`)

	if code := run([]string{"panel", "servers"}); code != 0 {
		t.Fatalf("panel servers exit %d: %s", code, errText())
	}
	if !strings.Contains(outText(), "srv1") {
		t.Errorf("servers output = %s", outText())
	}
	if got := api.find("GET", "/api/client"); len(got) != 1 || got[0].Auth != keyAuth {
		t.Errorf("panel servers calls = %+v", got)
	}

	if code := run([]string{"panel", "power", "srv1", "restart"}); code != 0 {
		t.Fatalf("power exit %d: %s", code, errText())
	}
	powerCalls := api.find("POST", "/api/client/servers/srv1/power")
	if len(powerCalls) != 1 || !strings.Contains(powerCalls[0].Body, `"signal":"restart"`) {
		t.Errorf("power calls = %+v", powerCalls)
	}

	// kill needs --yes and is refused without it.
	if code := run([]string{"panel", "power", "srv1", "kill"}); code != 1 {
		t.Fatalf("kill without --yes exit %d", code)
	}
	if len(api.find("POST", "/api/client/servers/srv1/power")) != 1 {
		t.Errorf("kill was sent without --yes")
	}
	if code := run([]string{"panel", "power", "srv1", "kill", "--yes"}); code != 0 {
		t.Fatalf("kill --yes exit %d: %s", code, errText())
	}

	if code := run([]string{"panel", "command", "srv1", "say", "hello"}); code != 0 {
		t.Fatalf("command exit %d: %s", code, errText())
	}
	cmds := api.find("POST", "/api/client/servers/srv1/command")
	if len(cmds) != 1 || !strings.Contains(cmds[0].Body, `"command":"say hello"`) {
		t.Errorf("command calls = %+v", cmds)
	}

	if code := run([]string{"panel", "files", "ls", "srv1", "--dir", "/plugins"}); code != 0 {
		t.Fatalf("files ls exit %d: %s", code, errText())
	}
	ls := api.find("GET", "/api/client/servers/srv1/files/list")
	if len(ls) != 1 || !strings.Contains(ls[0].Query, "directory=%2Fplugins") {
		t.Errorf("files ls calls = %+v", ls)
	}

	if code := run([]string{"panel", "files", "read", "srv1", "/server.properties"}); code != 0 {
		t.Fatalf("files read exit %d: %s", code, errText())
	}
	if !strings.Contains(outText(), "hello file") {
		t.Errorf("files read output = %s", outText())
	}

	if code := run([]string{"panel", "files", "write", "srv1", "/a.txt", "--content", "new text"}); code != 0 {
		t.Fatalf("files write exit %d: %s", code, errText())
	}
	writes := api.find("POST", "/api/client/servers/srv1/files/write")
	if len(writes) != 1 || writes[0].Body != "new text" || !strings.Contains(writes[0].Query, "file=%2Fa.txt") {
		t.Errorf("files write calls = %+v", writes)
	}

	// delete needs --yes and sends root + files.
	if code := run([]string{"panel", "files", "delete", "srv1", "/a.txt"}); code != 1 {
		t.Fatalf("files delete without --yes exit %d", code)
	}
	if code := run([]string{"panel", "files", "delete", "srv1", "/a.txt", "/b.txt", "--yes"}); code != 0 {
		t.Fatalf("files delete exit %d: %s", code, errText())
	}
	dels := api.find("POST", "/api/client/servers/srv1/files/delete")
	if len(dels) != 1 || !strings.Contains(dels[0].Body, `"/a.txt"`) || !strings.Contains(dels[0].Body, `"/b.txt"`) || !strings.Contains(dels[0].Body, `"root":"/"`) {
		t.Errorf("files delete calls = %+v", dels)
	}

	if code := run([]string{"panel", "resources", "srv1"}); code != 0 {
		t.Fatalf("resources exit %d: %s", code, errText())
	}
	if !strings.Contains(outText(), "running") {
		t.Errorf("resources output = %s", outText())
	}
}

func TestBillingCommandsAndPanelKeyManagement(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	token := "zbt_billing_cmd_token_1234567890"
	panelKey := "ptlc_abcdefghijk0123456789abcdef0123456789abcdef"
	if err := saveConfig(&Config{
		BillingURL: api.srv.URL, PanelURL: api.srv.URL,
		BillingToken: token, TokenID: 1, TokenPrefix: "zbt_bill",
		PanelKey: panelKey, PanelKeyID: "ptlc_abcdefghijk",
	}); err != nil {
		t.Fatal(err)
	}
	auth := "Bearer " + token
	panelAuth := "Bearer " + panelKey

	api.json("GET", "/api/servers", 200, `[{"id":11,"identifier":"srv1","name":"bot"}]`)
	api.json("GET", "/api/servers/11", 200, `{"id":11,"identifier":"srv1"}`)
	api.json("GET", "/api/auth/me", 200, `{"email":"c@example.test","credits":120.5,"creditsMinor":12050,"aiCredits":0}`)
	api.json("GET", "/api/user/accounting/transactions", 200, `[{"id":1,"amount":-50}]`)
	api.json("GET", "/api/payment/invoices", 200, `[{"id":7,"status":"paid"}]`)
	api.json("GET", "/api/payment/invoices/7", 200, `{"id":7,"status":"paid"}`)
	api.json("GET", "/api/tickets", 200, `{"data":[{"id":3,"subject":"help"}]}`)
	api.json("GET", "/api/tickets/3", 200, `{"id":3,"subject":"help","replies":[]}`)
	api.json("POST", "/api/tickets", 200, `{"id":4,"subject":"new"}`)
	api.json("POST", "/api/tickets/3/replies", 200, `{"message":"ok"}`)
	// Panel API keys are managed through the panel client API with the panel key.
	api.json("GET", "/api/client/account/api-keys", 200, `{"object":"list","data":[{"object":"api_key","attributes":{"identifier":"ptlc_abcdefghijk"}}]}`)
	api.json("POST", "/api/client/account/api-keys", 200, `{"object":"api_key","attributes":{"identifier":"ptlc_zzzzzzzzzzz"},"meta":{"secret_token":"0123456789abcdef0123456789abcdef"}}`)
	api.json("DELETE", "/api/client/account/api-keys/ptlc_abcdefghijk", 200, `{"message":"API key revoked."}`)

	cases := [][]string{
		{"servers"},
		{"server", "11"},
		{"wallet"},
		{"invoices"},
		{"invoice", "7"},
		{"tickets"},
		{"ticket", "3"},
		{"ticket", "create", "--subject", "new", "--message", "hello", "--priority", "high", "--server", "11"},
		{"ticket", "reply", "3", "--message", "ok"},
		{"panel-keys", "list"},
		{"panel-keys", "create", "--description", "ci", "--ips", "203.0.113.7,198.51.100.0/24"},
		{"panel-keys", "revoke", "ptlc_abcdefghijk", "--yes"},
	}
	for _, args := range cases {
		if code := run(args); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errText())
		}
		if strings.TrimSpace(outText()) == "" {
			t.Errorf("%v printed nothing", args)
		}
	}

	for _, c := range []struct{ method, path string }{
		{"GET", "/api/servers"},
		{"GET", "/api/servers/11"},
		{"GET", "/api/payment/invoices"},
		{"GET", "/api/tickets/3"},
	} {
		got := api.find(c.method, c.path)
		if len(got) == 0 || got[0].Auth != auth {
			t.Errorf("%s %s calls = %+v", c.method, c.path, got)
		}
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/client/account/api-keys"},
		{"POST", "/api/client/account/api-keys"},
		{"DELETE", "/api/client/account/api-keys/ptlc_abcdefghijk"},
	} {
		got := api.find(c.method, c.path)
		if len(got) != 1 || got[0].Auth != panelAuth {
			t.Errorf("panel key %s %s calls = %+v, want one call with the panel key", c.method, c.path, got)
		}
	}
	if len(api.find("GET", "/api/auth/me/ptero/api-keys")) != 0 || len(api.find("POST", "/api/auth/me/ptero/api-keys")) != 0 || len(api.find("DELETE", "/api/auth/me/ptero/api-keys/ptlc_abcdefghijk")) != 0 {
		t.Errorf("CLI called the session-only billing panel-key endpoints")
	}

	created := api.find("POST", "/api/tickets")
	if len(created) != 1 || !strings.Contains(created[0].Body, `"subject":"new"`) || !strings.Contains(created[0].Body, `"serverId":11`) || !strings.Contains(created[0].Body, `"priority":"high"`) {
		t.Errorf("ticket create body = %+v", created)
	}
	replies := api.find("POST", "/api/tickets/3/replies")
	if len(replies) != 1 || !strings.Contains(replies[0].Body, `"message":"ok"`) {
		t.Errorf("ticket reply body = %+v", replies)
	}
	keyCreate := api.find("POST", "/api/client/account/api-keys")
	if len(keyCreate) != 1 || !strings.Contains(keyCreate[0].Body, `"description":"ci"`) || !strings.Contains(keyCreate[0].Body, `203.0.113.7`) {
		t.Errorf("panel key create body = %+v", keyCreate)
	}

	// revoke needs --yes.
	if code := run([]string{"panel-keys", "revoke", "ptlc_abcdefghijk"}); code != 1 {
		t.Fatalf("panel-keys revoke without --yes exit %d", code)
	}
}

func TestPanelLinkWithKeyAndLogout(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{BillingURL: api.srv.URL, PanelURL: api.srv.URL}); err != nil {
		t.Fatal(err)
	}
	key := "ptlc_abcdefghijk0123456789abcdef0123456789abcdef"
	api.json("GET", "/api/client/account", 200, `{"object":"user","attributes":{"email":"c@example.test"}}`)
	api.json("DELETE", "/api/client/account/api-keys/ptlc_abcdefghijk", 200, `{"message":"API key revoked."}`)

	if code := run([]string{"panel", "link", "--key", key}); code != 0 {
		t.Fatalf("panel link --key exit %d: %s", code, errText())
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PanelKey != key || cfg.PanelKeyID != "ptlc_abcdefghijk" {
		t.Errorf("config = %+v", cfg)
	}
	acct := api.find("GET", "/api/client/account")
	if len(acct) != 1 || acct[0].Auth != "Bearer "+key {
		t.Errorf("account call = %+v", acct)
	}

	// Billing token present too: panel logout revokes the panel key through
	// the panel API with the key itself (billing's panel-key endpoint is
	// session-only and cannot be called with a zbt_ token).
	cfg.BillingToken = "zbt_link_token_1234567890"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"panel", "logout"}); code != 0 {
		t.Fatalf("panel logout exit %d: %s", code, errText())
	}
	dels := api.find("DELETE", "/api/client/account/api-keys/ptlc_abcdefghijk")
	if len(dels) != 1 || dels[0].Auth != "Bearer "+key {
		t.Errorf("panel logout revoke calls = %+v, want one DELETE with the panel key", dels)
	}
	if len(api.find("DELETE", "/api/auth/me/ptero/api-keys/ptlc_abcdefghijk")) != 0 {
		t.Errorf("panel logout called the session-only billing endpoint")
	}
	after, _ := loadConfig()
	if after.PanelKey != "" || after.PanelKeyID != "" {
		t.Errorf("panel key still in config: %+v", after)
	}
}

func TestEnvOverridesConfig(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{
		BillingURL: "https://from-config.invalid", PanelURL: "https://from-config.invalid",
		BillingToken: "zbt_config_token", PanelKey: "ptlc_config_key",
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZB_BILLING_TOKEN", "zbt_env_token")
	t.Setenv("ZB_PANEL_KEY", "ptlc_env_key")
	t.Setenv("ZB_BILLING_URL", api.srv.URL)
	t.Setenv("ZB_PANEL_URL", api.srv.URL)

	api.json("GET", "/api/servers", 200, `[]`)
	if code := run([]string{"servers"}); code != 0 {
		t.Fatalf("servers exit %d: %s", code, errText())
	}
	got := api.find("GET", "/api/servers")
	if len(got) != 1 || got[0].Auth != "Bearer zbt_env_token" {
		t.Errorf("env token was not used: %+v", got)
	}
	cfg, _ := loadConfig()
	if cfg.billingURL() != api.srv.URL || cfg.panelKey() != "ptlc_env_key" {
		t.Errorf("effective config = %s / %s", cfg.billingURL(), cfg.panelKey())
	}
}

func TestManualLoginVerifiesThePastedTokenEvenWhenEnvIsSet(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	t.Setenv("ZB_BILLING_TOKEN", "zbt_env_old_token_1234567890")
	pasted := "zbt_pasted_new_token_1234567890"
	api.on("GET", "/api/auth/me", func(w http.ResponseWriter, r *http.Request, _ string) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+pasted {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"message":"Unauthenticated."}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":3,"email":"pasted@example.test","username":"pasted"}`))
	})
	if code := run([]string{"login", "--token", pasted}); code != 0 {
		t.Fatalf("login exit %d: %s", code, errText())
	}
	got := api.find("GET", "/api/auth/me")
	if len(got) != 1 || got[0].Auth != "Bearer "+pasted {
		t.Errorf("verification call = %+v, want the pasted token", got)
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BillingToken != pasted || cfg.UserEmail != "pasted@example.test" {
		t.Errorf("config = %+v", cfg)
	}
}

func TestManualLoginRejectedTokenIsNotSaved(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	api.json("GET", "/api/auth/me", 401, `{"message":"Unauthenticated."}`)
	if code := run([]string{"login", "--token", "zbt_rejected_token_1234567890"}); code != 1 {
		t.Fatalf("rejected login exit %d", code)
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BillingToken != "" {
		t.Errorf("a rejected token was saved: %+v", cfg)
	}
}

func TestFilesDeleteRefusesWholeRootAndTraversal(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{BillingURL: api.srv.URL, PanelURL: api.srv.URL, PanelKey: "ptlc_abcdefghijk0123456789abcdef0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"/", ".", "..", "../secret", "a/../b"} {
		if code := run([]string{"panel", "files", "delete", "srv1", bad, "--yes"}); code != 1 {
			t.Errorf("deleting %q: exit %d", bad, code)
		}
	}
	if n := len(api.find("POST", "/api/client/servers/srv1/files/delete")); n != 0 {
		t.Errorf("an unsafe delete was sent (%d calls)", n)
	}
}

func TestPanelCommandKeepsFlagsAfterDoubleDash(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{BillingURL: api.srv.URL, PanelURL: api.srv.URL, PanelKey: "ptlc_abcdefghijk0123456789abcdef0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	api.json("POST", "/api/client/servers/srv1/command", 204, ``)
	if code := run([]string{"panel", "command", "srv1", "--", "time", "set", "--day"}); code != 0 {
		t.Fatalf("exit %d: %s", code, errText())
	}
	got := api.find("POST", "/api/client/servers/srv1/command")
	if len(got) != 1 || !strings.Contains(got[0].Body, `"command":"time set --day"`) {
		t.Errorf("command calls = %+v", got)
	}
}

func TestTicketServerIdMustBeASingleNumber(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{BillingURL: api.srv.URL, BillingToken: "zbt_ticket_token_1234567890"}); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"ticket", "create", "--subject", "s", "--message", "m", "--server", "11abc"}); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if n := len(api.find("POST", "/api/tickets")); n != 0 {
		t.Errorf("a ticket with a bad server id was sent")
	}
}

func TestPlainHTTPBaseURLIsRefused(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{BillingURL: api.srv.URL, BillingToken: "zbt_http_token_1234567890"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZB_BILLING_URL", "http://billing.example.test")
	if code := run([]string{"servers"}); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errText(), "https") {
		t.Errorf("stderr = %s", errText())
	}
}

func TestVerificationTargetRejectsOtherHostsAndSchemes(t *testing.T) {
	billing := "https://zero-bot.net"
	for _, u := range []string{"https://zero-bot.net/device?code=ABCD", "https://ZERO-BOT.NET/device"} {
		if _, good := verificationTarget(billing, u); !good {
			t.Errorf("verificationTarget(%q) rejected", u)
		}
	}
	for _, u := range []string{"file:///tmp/x", "https://evil.example/device", "http://zero-bot.net/device", "-flag", "javascript:alert(1)", ""} {
		if got, good := verificationTarget(billing, u); good {
			t.Errorf("verificationTarget(%q) = %q, want rejected", u, got)
		}
	}
}

func TestAuthStatusHidesConfigIdentityWhenEnvTokenIsSet(t *testing.T) {
	api := newFakeAPI(t)
	setupCLI(t, api)
	if err := saveConfig(&Config{BillingURL: api.srv.URL, BillingToken: "zbt_cfg_token_1234567890", UserEmail: "cfg@example.test", TokenScope: "full"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZB_BILLING_TOKEN", "zbt_env_token_1234567890")
	if code := run([]string{"auth", "status"}); code != 0 {
		t.Fatalf("exit %d: %s", code, errText())
	}
	var status map[string]any
	if err := json.Unmarshal([]byte(outText()), &status); err != nil {
		t.Fatal(err)
	}
	if status["fromEnv"] != "ZB_BILLING_TOKEN" {
		t.Errorf("status = %v", status)
	}
	if _, ok := status["email"]; ok {
		t.Errorf("status showed the config identity under an env token: %v", status)
	}
}

func TestSaveConfigIsAtomicAcrossConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZB_CONFIG", filepath.Join(dir, "zb", "config.json"))
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := saveConfig(&Config{BillingToken: "zbt_token_1234567890", TokenID: i}); err != nil {
				t.Errorf("saveConfig %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("config after concurrent writes: %v", err)
	}
	if cfg.BillingToken != "zbt_token_1234567890" {
		t.Errorf("config = %+v", cfg)
	}
	info, err := os.Stat(filepath.Join(dir, "zb", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
}
