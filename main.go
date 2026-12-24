// zb is the ZeroBot CLI for customers and their AI agents: billing (personal
// zbt_ API tokens) and the game panel (ptlc_ client API keys), signing in
// through the browser the way `gh auth login` does.
package main

import (
	"fmt"
	"io"
	"os"
)

const version = "0.1.0"

// stdout and stderr are package variables so tests can capture output.
var (
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
)

func usage() {
	fmt.Fprint(stderr, `zb — ZeroBot CLI (billing + game panel)

Sign in
  zb login [--no-browser] [--name NAME]   browser sign-in (device flow, like gh auth login)
  zb login --token zbt_... [--panel-key ptlc_...]
  zb auth status | zb auth logout
  zb panel link [--key ptlc_...] [--description D] | zb panel logout

Billing (personal API token, read-only or full)
  zb me                                   your account
  zb servers | zb server <id>             your servers
  zb wallet                               credits and transactions
  zb invoices | zb invoice <id>           invoices
  zb tickets | zb ticket <id>             support tickets
  zb ticket create --subject S --message M [--priority low|medium|high] [--server ID]
  zb ticket reply <id> --message M
  zb panel-keys list | create --description D [--ips a,b] | revoke <id> --yes

Game panel (client API key)
  zb panel servers | zb panel server <id>
  zb panel power <id> start|stop|restart|kill [--yes for kill]
  zb panel command <id> <command...>      send a console command
  zb panel files ls <id> [--dir /]
  zb panel files read <id> <path>
  zb panel files write <id> <path> --content TEXT | --from FILE
  zb panel files delete <id> <path...> --yes
  zb panel backups <id> | startup <id> | network <id> | resources <id>

Output is JSON. Credentials live in ~/.config/zb/config.json (0600); env
variables win: ZB_BILLING_TOKEN, ZB_PANEL_KEY, ZB_BILLING_URL, ZB_PANEL_URL.
`)
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	cmd := args[0]
	rest := args[1:]
	var err error
	switch cmd {
	case "login":
		err = cmdLogin(rest)
	case "auth":
		err = cmdAuth(rest)
	case "me":
		err = cmdMe(rest)
	case "servers":
		err = cmdServers(rest)
	case "server":
		err = cmdServer(rest)
	case "wallet":
		err = cmdWallet(rest)
	case "invoices":
		err = cmdInvoices(rest)
	case "invoice":
		err = cmdInvoice(rest)
	case "tickets":
		err = cmdTickets(rest)
	case "ticket":
		err = cmdTicket(rest)
	case "panel-keys":
		err = cmdPanelKeys(rest)
	case "panel":
		err = cmdPanel(rest)
	case "help", "-h", "--help":
		usage()
		return 0
	case "version", "--version":
		fmt.Fprintln(stdout, "zb "+version)
		return 0
	default:
		fmt.Fprintf(stderr, "zb: unknown command %q\n\n", cmd)
		usage()
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "zb: "+err.Error())
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:]))
}
