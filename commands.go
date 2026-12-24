package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// argParser reads --flags and positionals in any order, so
// `zb panel power <id> kill --yes` and `zb panel power --yes <id> kill` both
// work.
type argParser struct {
	flags map[string]string
	bools map[string]bool
	pos   []string
}

func parseArgs(raw []string, valueFlags, boolFlags []string) (*argParser, error) {
	values := map[string]bool{}
	for _, f := range valueFlags {
		values[f] = true
	}
	bools := map[string]bool{"json": true}
	for _, f := range boolFlags {
		bools[f] = true
	}
	a := &argParser{flags: map[string]string{}, bools: map[string]bool{}}
	for i := 0; i < len(raw); i++ {
		s := raw[i]
		if s == "--" {
			// Everything after -- is positional, so a console command can
			// contain its own --flags.
			a.pos = append(a.pos, raw[i+1:]...)
			break
		}
		if !strings.HasPrefix(s, "--") {
			a.pos = append(a.pos, s)
			continue
		}
		name := strings.TrimPrefix(s, "--")
		val := ""
		hasVal := false
		if eq := strings.Index(name, "="); eq >= 0 {
			val = name[eq+1:]
			name = name[:eq]
			hasVal = true
		}
		if bools[name] {
			a.bools[name] = true
			continue
		}
		if values[name] {
			if !hasVal {
				if i+1 >= len(raw) {
					return nil, fmt.Errorf("--%s needs a value", name)
				}
				i++
				val = raw[i]
			}
			a.flags[name] = val
			continue
		}
		return nil, fmt.Errorf("unknown flag --%s", name)
	}
	return a, nil
}

func (a *argParser) need(pos int, what string) (string, error) {
	if len(a.pos) <= pos || strings.TrimSpace(a.pos[pos]) == "" {
		return "", fmt.Errorf("missing %s", what)
	}
	return a.pos[pos], nil
}

func (a *argParser) needYes(what string) error {
	if !a.bools["yes"] {
		return fmt.Errorf("%s is destructive: pass --yes to confirm", what)
	}
	return nil
}

// ── Billing ─────────────────────────────────────────────────────────────

func cmdMe(args []string) error {
	if _, err := parseArgs(args, nil, nil); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "GET", "/api/auth/me", nil)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func cmdServers(args []string) error {
	if _, err := parseArgs(args, nil, nil); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "GET", "/api/servers", nil)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func cmdServer(args []string) error {
	a, err := parseArgs(args, nil, nil)
	if err != nil {
		return err
	}
	id, err := a.need(0, "server id")
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "GET", "/api/servers/"+escapePath(id), nil)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func cmdWallet(args []string) error {
	if _, err := parseArgs(args, nil, nil); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	meRaw, err := billingCall(cfg, "GET", "/api/auth/me", nil)
	if err != nil {
		return err
	}
	txRaw, err := billingCall(cfg, "GET", "/api/user/accounting/transactions", nil)
	if err != nil {
		return err
	}
	var me map[string]any
	_ = json.Unmarshal(meRaw, &me)
	var tx any
	_ = json.Unmarshal(txRaw, &tx)
	out := map[string]any{
		"credits":      me["credits"],
		"creditsMinor": me["creditsMinor"],
		"aiCredits":    me["aiCredits"],
		"transactions": tx,
	}
	return printJSON(out)
}

func cmdInvoices(args []string) error {
	if _, err := parseArgs(args, nil, nil); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "GET", "/api/payment/invoices", nil)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func cmdInvoice(args []string) error {
	a, err := parseArgs(args, nil, nil)
	if err != nil {
		return err
	}
	id, err := a.need(0, "invoice id")
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "GET", "/api/payment/invoices/"+escapePath(id), nil)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func cmdTickets(args []string) error {
	if _, err := parseArgs(args, nil, nil); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "GET", "/api/tickets", nil)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func cmdTicket(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: zb tickets | zb ticket <id> | zb ticket create --subject S --message M | zb ticket reply <id> --message M")
	}
	switch args[0] {
	case "create":
		return ticketCreate(args[1:])
	case "reply":
		return ticketReply(args[1:])
	default:
		a, err := parseArgs(args, nil, nil)
		if err != nil {
			return err
		}
		id, err := a.need(0, "ticket id")
		if err != nil {
			return err
		}
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		raw, err := billingCall(cfg, "GET", "/api/tickets/"+escapePath(id), nil)
		if err != nil {
			return err
		}
		return printRawJSON(raw)
	}
}

func ticketCreate(args []string) error {
	a, err := parseArgs(args, []string{"subject", "message", "priority", "server"}, nil)
	if err != nil {
		return err
	}
	subject := strings.TrimSpace(a.flags["subject"])
	message := strings.TrimSpace(a.flags["message"])
	if subject == "" || message == "" {
		return errors.New("usage: zb ticket create --subject S --message M [--priority low|medium|high] [--server ID]")
	}
	body := map[string]any{"subject": subject, "message": message}
	if p := strings.TrimSpace(a.flags["priority"]); p != "" {
		body["priority"] = p
	}
	if s := strings.TrimSpace(a.flags["server"]); s != "" {
		id, err := strconv.Atoi(s)
		if err != nil || id <= 0 {
			return errors.New("--server must be a numeric server id")
		}
		body["serverId"] = id
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "POST", "/api/tickets", body)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func ticketReply(args []string) error {
	a, err := parseArgs(args, []string{"message"}, nil)
	if err != nil {
		return err
	}
	id, err := a.need(0, "ticket id")
	if err != nil {
		return err
	}
	message := strings.TrimSpace(a.flags["message"])
	if message == "" {
		return errors.New("usage: zb ticket reply <id> --message M")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	raw, err := billingCall(cfg, "POST", "/api/tickets/"+escapePath(id)+"/replies", map[string]any{"message": message})
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

func cmdPanelKeys(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: zb panel-keys list | create --description D [--ips a,b] | revoke <identifier> --yes")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	switch args[0] {
	case "list":
		raw, err := billingCall(cfg, "GET", "/api/auth/me/ptero/api-keys", nil)
		if err != nil {
			return err
		}
		return printRawJSON(raw)
	case "create":
		a, err := parseArgs(args[1:], []string{"description", "ips"}, nil)
		if err != nil {
			return err
		}
		description := strings.TrimSpace(a.flags["description"])
		if description == "" {
			description = defaultDeviceName("")
		}
		ips := []string{}
		for _, p := range strings.FieldsFunc(a.flags["ips"], func(r rune) bool { return r == ',' || r == ' ' }) {
			if p = strings.TrimSpace(p); p != "" {
				ips = append(ips, p)
			}
		}
		body := map[string]any{"description": description}
		if len(ips) > 0 {
			body["allowed_ips"] = ips
		}
		raw, err := billingCall(cfg, "POST", "/api/auth/me/ptero/api-keys", body)
		if err != nil {
			return err
		}
		return printRawJSON(raw)
	case "revoke":
		a, err := parseArgs(args[1:], nil, []string{"yes"})
		if err != nil {
			return err
		}
		id, err := a.need(0, "panel key identifier")
		if err != nil {
			return err
		}
		if err := a.needYes("revoking a panel API key"); err != nil {
			return err
		}
		raw, err := billingCall(cfg, "DELETE", "/api/auth/me/ptero/api-keys/"+escapePath(id), nil)
		if err != nil {
			return err
		}
		return printRawJSON(raw)
	default:
		return fmt.Errorf("unknown panel-keys command %q (try: list, create, revoke)", args[0])
	}
}

// ── Panel (client API, ptlc_ key) ────────────────────────────────────────

func cmdPanel(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: zb panel servers | server <id> | power <id> <signal> | command <id> <cmd> | files ls|read|write|delete <id> ... | backups|startup|network|resources <id> | link | logout")
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "servers":
		if _, err := parseArgs(rest, nil, nil); err != nil {
			return err
		}
		raw, err := panelCall(cfg, "GET", "/api/client", nil)
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	case "server":
		a, err := parseArgs(rest, nil, nil)
		if err != nil {
			return err
		}
		id, err := a.need(0, "server identifier")
		if err != nil {
			return err
		}
		raw, err := panelCall(cfg, "GET", "/api/client/servers/"+escapePath(id), nil)
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	case "power":
		a, err := parseArgs(rest, nil, []string{"yes"})
		if err != nil {
			return err
		}
		id, err := a.need(0, "server identifier")
		if err != nil {
			return err
		}
		signal, err := a.need(1, "signal (start|stop|restart|kill)")
		if err != nil {
			return err
		}
		switch signal {
		case "start", "stop", "restart":
		case "kill":
			if err := a.needYes("killing a server"); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown power signal %q (start|stop|restart|kill)", signal)
		}
		raw, err := panelCall(cfg, "POST", "/api/client/servers/"+escapePath(id)+"/power", map[string]any{"signal": signal})
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	case "command", "console":
		a, err := parseArgs(rest, nil, nil)
		if err != nil {
			return err
		}
		id, err := a.need(0, "server identifier")
		if err != nil {
			return err
		}
		if len(a.pos) < 2 {
			return errors.New("usage: zb panel command <server> <command...>")
		}
		command := strings.Join(a.pos[1:], " ")
		raw, err := panelCall(cfg, "POST", "/api/client/servers/"+escapePath(id)+"/command", map[string]any{"command": command})
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	case "files":
		return cmdPanelFiles(cfg, rest)

	case "backups":
		return panelGet(cfg, rest, "backups")
	case "startup":
		return panelGet(cfg, rest, "startup")
	case "network":
		return panelGet(cfg, rest, "network/allocations")
	case "resources":
		return panelGet(cfg, rest, "resources")

	case "link":
		return cmdPanelLink(cfg, rest)
	case "logout":
		return cmdPanelLogout(cfg)
	default:
		return fmt.Errorf("unknown panel command %q", sub)
	}
}

func panelGet(cfg *Config, args []string, path string) error {
	a, err := parseArgs(args, nil, nil)
	if err != nil {
		return err
	}
	id, err := a.need(0, "server identifier")
	if err != nil {
		return err
	}
	raw, err := panelCall(cfg, "GET", "/api/client/servers/"+escapePath(id)+"/"+path, nil)
	if err != nil {
		return err
	}
	return printRawJSON(raw)
}

// unsafeDeletePath says whether a path the user asked to delete could wipe
// the whole server or step outside the server's root.
func unsafeDeletePath(p string) bool {
	t := strings.TrimSpace(p)
	if t == "" || t == "/" || t == "." || t == ".." {
		return true
	}
	for _, seg := range strings.Split(strings.ReplaceAll(t, "\\", "/"), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func cmdPanelFiles(cfg *Config, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: zb panel files ls|read|write|delete <server> ...")
	}
	op := args[0]
	rest := args[1:]
	switch op {
	case "ls":
		a, err := parseArgs(rest, []string{"dir"}, nil)
		if err != nil {
			return err
		}
		id, err := a.need(0, "server identifier")
		if err != nil {
			return err
		}
		dir := a.flags["dir"]
		if dir == "" {
			dir = "/"
		}
		q := url.Values{}
		q.Set("directory", dir)
		raw, err := panelCall(cfg, "GET", "/api/client/servers/"+escapePath(id)+"/files/list"+withQuery("", q), nil)
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	case "read":
		a, err := parseArgs(rest, nil, nil)
		if err != nil {
			return err
		}
		id, err := a.need(0, "server identifier")
		if err != nil {
			return err
		}
		file, err := a.need(1, "file path")
		if err != nil {
			return err
		}
		q := url.Values{}
		q.Set("file", file)
		raw, err := panelCall(cfg, "GET", "/api/client/servers/"+escapePath(id)+"/files/contents"+withQuery("", q), nil)
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	case "write":
		a, err := parseArgs(rest, []string{"content", "from"}, nil)
		if err != nil {
			return err
		}
		id, err := a.need(0, "server identifier")
		if err != nil {
			return err
		}
		file, err := a.need(1, "file path")
		if err != nil {
			return err
		}
		var content []byte
		if from := strings.TrimSpace(a.flags["from"]); from != "" {
			f, err := os.Open(from)
			if err != nil {
				return fmt.Errorf("read %s: %w", from, err)
			}
			defer f.Close()
			content, err = io.ReadAll(io.LimitReader(f, (64<<20)+1))
			if err != nil {
				return fmt.Errorf("read %s: %w", from, err)
			}
			if len(content) > 64<<20 {
				return fmt.Errorf("read %s: file is larger than 64 MiB", from)
			}
		} else if c, ok := a.flags["content"]; ok {
			content = []byte(c)
		} else {
			return errors.New("usage: zb panel files write <server> <path> --content TEXT | --from FILE")
		}
		q := url.Values{}
		q.Set("file", file)
		raw, err := panelCallRaw(cfg, "POST", "/api/client/servers/"+escapePath(id)+"/files/write"+withQuery("", q), content, "text/plain")
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	case "delete":
		a, err := parseArgs(rest, nil, []string{"yes"})
		if err != nil {
			return err
		}
		id, err := a.need(0, "server identifier")
		if err != nil {
			return err
		}
		if len(a.pos) < 2 {
			return errors.New("usage: zb panel files delete <server> <path...> --yes")
		}
		if err := a.needYes("deleting server files"); err != nil {
			return err
		}
		files := a.pos[1:]
		for _, f := range files {
			if unsafeDeletePath(f) {
				return fmt.Errorf("refusing to delete %q: pass a concrete file or folder path inside the server", f)
			}
		}
		raw, err := panelCall(cfg, "POST", "/api/client/servers/"+escapePath(id)+"/files/delete", map[string]any{
			"root":  "/",
			"files": files,
		})
		if err != nil {
			return err
		}
		return printRawJSON(raw)

	default:
		return fmt.Errorf("unknown files command %q (try: ls, read, write, delete)", op)
	}
}

func cmdPanelLink(cfg *Config, args []string) error {
	a, err := parseArgs(args, []string{"key", "description", "panel-url"}, nil)
	if err != nil {
		return err
	}
	if u := strings.TrimSpace(a.flags["panel-url"]); u != "" {
		cfg.PanelURL = strings.TrimRight(u, "/")
	}
	if key := strings.TrimSpace(a.flags["key"]); key != "" {
		if !strings.HasPrefix(key, "ptlc_") {
			return errors.New("that does not look like a panel client API key (it starts with ptlc_)")
		}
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
		return printJSON(map[string]any{"linked": true, "identifier": cfg.PanelKeyID, "panelUrl": cfg.panelURL()})
	}
	if cfg.billingToken() == "" {
		return errors.New("no billing login: run `zb login` first, or pass --key ptlc_...")
	}
	description := strings.TrimSpace(a.flags["description"])
	if description == "" {
		description = defaultDeviceName("")
	}
	if err := createAndSavePanelKey(cfg, description); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "✓ Panel API key ready (%s)\n", cfg.PanelKeyID)
	return printJSON(map[string]any{"linked": true, "identifier": cfg.PanelKeyID, "panelUrl": cfg.panelURL()})
}

func cmdPanelLogout(cfg *Config) error {
	revoked := false
	if cfg.PanelKeyID != "" && cfg.billingToken() != "" {
		if _, err := billingCall(cfg, "DELETE", "/api/auth/me/ptero/api-keys/"+escapePath(cfg.PanelKeyID), nil); err != nil {
			fmt.Fprintf(stderr, "! Could not revoke the panel key on the server: %v\n", err)
		} else {
			revoked = true
		}
	}
	if !revoked && cfg.PanelKeyID != "" {
		fmt.Fprintln(stderr, "! Revoke the key in Settings → Profile → Panel API Keys, or with `zb panel-keys revoke "+cfg.PanelKeyID+" --yes`")
	}
	cfg.PanelKey = ""
	cfg.PanelKeyID = ""
	if err := saveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintln(stderr, "✓ Panel key removed from this machine")
	return printJSON(map[string]any{"loggedOut": true, "revokedOnServer": revoked})
}
