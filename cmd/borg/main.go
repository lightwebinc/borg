// Command borg runs an organization and its groups on overlay hosts, and
// reads them as a member: it creates an identity home and halls, begins an
// organization and issues its members BRC-52 grants, keeps the roll on a
// chain of mined tokens, creates groups whose every removal begins a new
// epoch with a fresh key wrapped only to the members who remain, revokes by
// the roll and by sweep, opens a group's epoch key as a member, reads the
// roll and memberships from one or several hosts checking every answer
// itself, pays a host's 402 for the priced history question, and settles
// the payments a host accepted as its payee.
//
// Exit codes: 0 done or verified; 1 refused (the evidence contradicts what
// was asked, or a payment was refused); 2 usage, configuration, local or
// transport error; 3 incomplete (hosts disagree, or a host held nothing
// where evidence was needed, which proves nothing either way).
// docs/usage.md is the reference.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/lightwebinc/bcommon/headers"

	"github.com/lightwebinc/borg/internal/config"
)

// version is stamped by the build; "dev" otherwise.
var version = "dev"

// The exit codes.
const (
	exitOK         = 0
	exitRefused    = 1
	exitUsage      = 2
	exitIncomplete = 3
)

const usageText = `usage: borg [global flags] <command> [flags] [arguments]

identity (a home):
  init [-from FILE]             create the home: identity key and coin pool;
                                -from: around another home's identity.json
  fund -txid TXID               import a mined payment you sent to the fund address
  fund -beef FILE|-             import that payment as the BEEF your wallet handed over
  fund [-blocks N] [-rescan]    coinbase: only on a regtest chain you run
                                (development and tests)
  hall new <name>               create a hall: <name>_<random suffix>, its topic,
                                and the BORG_HALLS line a host takes
  hall list                     the halls this home created
  doctor                        local state, rotation debt and reachability; reads only

the organization (this home's identity key is the organization):
  org create <name>             begin the organization: its chain, first grants;
                                opaque unless -public
  org show                      its chain, grants, groups and rotation debt
  org add <key>... -group G     add members to a group (granting them first)
  org remove <key>... [-group G]
                                remove from a group, a new epoch; without -group,
                                offboard: revoke every grant and leave every group
  org rekey <old> <new>         a member's key change: every group rotates
  org signer                    grant the organization's signer key and add it to
                                every group, so a second home can catch up
  org sync                      rebuild this home's record of the organization
                                from the hosts: chains, roll, epoch keys
  org due [-apply]              the removals due: members whose grant is no longer
                                current, and those expiring soon; -apply removes
  grant issue <key>             issue a membership grant and admit it to the roll
  grant revoke <key|txid>...    revoke by the roll and by sweep (-by)
  role define <name>            a role and the permissions it carries (-permission)
  role retire <name> | role list
  bind <role> -to <group|key>   give the role to a group or to one key (-only, -expiry)
  unbind <txid>                 retire one binding
  policy [show] [-role|-bound]  the organization's policy set, read from the hosts;
                                -role or -bound asks for part of it, with a path
  policy check <key> <perm>     decide one permission as a service does: from the
                                hosts, against this machine's own block headers
  group create <name>           a group with a fresh epoch key, wrapped to each member
  group list                    the organization's groups
  epoch rotate <group>          begin a new epoch with the same members
  kill -confirm KILL [-yes]     sweep every grant and record tree: the whole roll
                                revoked, every grant and wrap retracted

a member, or anyone reading:
  key                           the key this home joins the organization under
                                (-org): made for it alone; the organization grants it
  open <group>                  open the group's epoch keys this key can open,
                                and say which it cannot; -write: writer evidence
  roll                          the roll, every grant verified, the root compared
  member <key>                  whether a key is a current member, and its grants
  member-of <key>               the groups whose members include a key
  history                       a priced question: pay the host's 402, read a chain
  terms [URL]                   a host's terms document
  fill [group...]               replay to each host what another host answered
                                and it lacks: chains, roll grants, wraps

a host's payee:
  payee key -out FILE           write BORG_PAYEE_KEY for this home's identity
  payee settle <payments.jsonl>...
                                take every payment a host accepted into the wallet

  version                       print the version

global flags:
  -config PATH        config file (default $BORG_HOME/config,
                      $XDG_CONFIG_HOME/borg/config, ~/.borg/config)
  -home DIR           the identity's home (default ~/.borg)
  -host-id ID         this host's identity for the home's lease, for a host
                      with no lasting identity of its own (a container);
                      keep it the same across restarts
  -take-lease         move the home's lease to this host: once, after
                      nothing on the host that holds it uses the home
  -hall HALL          the hall identifier <name>_<suffix>
  -org KEY            the organization a member reads (default: this home's own)
  -hosts URLS         overlay hosts, comma separated: every host a reader asks,
                      and in mode unicast every host a publisher submits to
  -chain SPEC         chain view: transactions, proofs and spends; woc:main,
                      woc:test, asset:URL (a node) or a list (default
                      woc:<network> on main and test)
  -header-url SOURCE  header source: woc:main, woc:test, bhs:URL, arcade:URL,
                      chaintracks:URL, wallet:URL or a bridge URL (default woc:<network>
                      on main and test)
  -settle SPEC        broadcast: arcade:main, arcade:test, arcade:URL, arc:URL,
                      rpc:URL or tcp:host:port (default arcade:<network> on
                      main and test)
  -fee-rate R         miner fee rate SATS/BYTES (default 100/1000)
  -fee-source S       static (default) or arc: the broadcaster's live policy
  -fee-floor N        the least fee a transaction pays, in satoshis
  -fee-max-rate R     the most a rate may be, SATS/BYTES
  -fee-max-tx N       the most fee one transaction may pay; above it, refused
  -mode MODE          plane (submit once to the facade; the default) or
                      unicast (submit to each of hosts)
  -network NET        main, test or regtest (default main)
  -quorum Q           hosts that must hold a carrier for it to count as
                      published: all (default), majority, one or N; tokens
                      and sweeps always need every host
  -timeout DUR        per request (default 15s)
  -v                  verbose
  -version            print the version and exit

Run 'borg <command> -h' for a command's flags. Exit codes: 0 done or
verified, 1 refused, 2 usage or transport error, 3 incomplete.
`

// exitError carries an exit code with a message.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func usage(format string, args ...any) error {
	return &exitError{exitUsage, fmt.Sprintf(format, args...)}
}

func refused(format string, args ...any) error {
	return &exitError{exitRefused, fmt.Sprintf(format, args...)}
}

func incomplete(format string, args ...any) error {
	return &exitError{exitIncomplete, fmt.Sprintf(format, args...)}
}

func isHelp(arg string) bool {
	return arg == "help" || arg == "-h" || arg == "-help" || arg == "--help"
}

// helpOrUsage answers a flag-parsing failure: a help request exits 0 (the
// FlagSet has printed its text), anything else is a usage error.
func helpOrUsage(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return &exitError{exitOK, ""}
	}
	return &exitError{exitUsage, ""}
}

// global is the resolved configuration and the shared flags.
type global struct {
	cfg     config.Config
	verbose bool
	// takeLease is -take-lease: move the home's lease to this host.
	takeLease bool
	// explicitSync is set by org sync, which catches up itself and prints
	// what it did: opening the publisher then does not do it first.
	explicitSync bool
	stdin        io.Reader
	stdout       io.Writer
	stderr       io.Writer
	getenv       func(string) string
}

// say writes a note to standard error. A note may quote what a host, a
// node or a record said, which is someone else's text: every note is
// filtered for the terminal.
func (g *global) say(format string, args ...any) {
	_, _ = fmt.Fprintln(g.stderr, plain(fmt.Sprintf(format, args...)))
}

type command func(ctx context.Context, g *global, args []string) error

var commands map[string]command

func init() {
	commands = map[string]command{
		"doctor":    cmdDoctor,
		"fill":      cmdFill,
		"epoch":     cmdEpoch,
		"fund":      cmdFund,
		"grant":     cmdGrant,
		"group":     cmdGroup,
		"hall":      cmdHall,
		"history":   cmdHistory,
		"init":      cmdInit,
		"kill":      cmdKill,
		"key":       cmdKey,
		"member":    cmdMember,
		"member-of": cmdMemberOf,
		"open":      cmdOpen,
		"org":       cmdOrg,
		"payee":     cmdPayee,
		"policy":    cmdPolicy,
		"bind":      cmdBind,
		"unbind":    cmdUnbind,
		"role":      cmdRole,
		"roll":      cmdRoll,
		"terms":     cmdTerms,
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}

// run is the whole command, with its streams and environment passed in so
// tests drive it in process.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("borg", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, usageText) }
	var (
		cfgPath   = fs.String("config", "", "")
		home      = fs.String("home", "", "")
		hostID    = fs.String("host-id", "", "")
		hall      = fs.String("hall", "", "")
		org       = fs.String("org", "", "")
		hosts     = fs.String("hosts", "", "")
		chain     = fs.String("chain", "", "")
		headerURL = fs.String("header-url", "", "")
		settle    = fs.String("settle", "", "")
		takeLease = fs.Bool("take-lease", false, "")
		feeRate   = fs.String("fee-rate", "", "")
		feeSource = fs.String("fee-source", "", "")
		feeFloor  = fs.String("fee-floor", "", "")
		feeMax    = fs.String("fee-max-rate", "", "")
		feeMaxTx  = fs.String("fee-max-tx", "", "")
		mode      = fs.String("mode", "", "")
		network   = fs.String("network", "", "")
		quorum    = fs.String("quorum", "", "")
		timeout   = fs.String("timeout", "", "")
		verbose   = fs.Bool("v", false, "")
		showVer   = fs.Bool("version", false, "")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if *showVer {
		_, _ = fmt.Fprintln(stdout, "borg", version)
		return exitOK
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return exitUsage
	}
	switch {
	case isHelp(rest[0]):
		_, _ = fmt.Fprint(stdout, usageText)
		return exitOK
	case rest[0] == "version":
		_, _ = fmt.Fprintln(stdout, "borg", version)
		return exitOK
	}
	cmd, ok := commands[rest[0]]
	if !ok {
		_, _ = fmt.Fprintf(stderr, "borg: unknown command %q\n", rest[0])
		fs.Usage()
		return exitUsage
	}
	cfg, err := config.Load(config.Path(*cfgPath, getenv), getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "borg:", err)
		return exitUsage
	}
	over := map[string]string{}
	for k, v := range map[string]string{"home": *home, "host_id": *hostID, "hall": *hall, "org": *org, "hosts": *hosts, "chain": *chain, "header_url": *headerURL,
		"settle": *settle, "fee_rate": *feeRate, "fee_source": *feeSource, "fee_floor": *feeFloor, "fee_max_rate": *feeMax,
		"fee_max_tx": *feeMaxTx, "mode": *mode, "network": *network, "quorum": *quorum, "timeout": *timeout} {
		if v != "" {
			over[k] = v
		}
	}
	if *hostID != "" {
		// -host-id is the value used, not the config file's.
		cfg.HostIDFile = ""
	}
	if cfg, err = cfg.Apply(over); err != nil {
		_, _ = fmt.Fprintln(stderr, "borg:", err)
		return exitUsage
	}
	if cfg, err = cfg.Resolve(); err == nil {
		err = cfg.CheckNetwork()
	}
	if err == nil {
		err = cfg.CheckHostID()
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "borg:", err)
		return exitUsage
	}
	if err := checkHeaderSource(cfg.HeaderURL, cfg.Network); err != nil {
		_, _ = fmt.Fprintln(stderr, "borg:", err)
		return exitUsage
	}
	g := &global{cfg: cfg, takeLease: *takeLease, verbose: *verbose, stdin: stdin, stdout: stdout, stderr: stderr, getenv: getenv}
	err = cmd(ctx, g, rest[1:])
	var ee *exitError
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &ee):
		if ee.msg != "" {
			_, _ = fmt.Fprintln(stderr, "borg:", plain(ee.msg))
		}
		return ee.code
	default:
		_, _ = fmt.Fprintln(stderr, "borg:", plain(err.Error()))
		return exitUsage
	}
}

// checkHeaderSource refuses a header source that does not parse, or a
// WhatsOnChain source for another network than the configured one.
func checkHeaderSource(spec, network string) error {
	if spec == "" {
		return nil
	}
	kind, _, implied, err := headers.Parse(spec)
	if err != nil {
		return err
	}
	if kind == headers.WhatsOnChain && implied != network {
		return fmt.Errorf("header source %s is the %s network but network is %s", spec, implied, network)
	}
	return nil
}

// headerClient is the configured header source, held to the network's
// proof-of-work floor when it serves header fields.
func (g *global) headerClient() (*headers.Client, error) {
	if g.cfg.HeaderURL == "" {
		return nil, usage("no header source: set header_url (or -header-url); a token or a grant is only as good as the headers it is checked against")
	}
	c := headers.New(g.cfg.HeaderURL)
	if c.Kind != headers.Native {
		c.Network = g.cfg.Network
	}
	c.Timeout, c.Token = g.cfg.Timeout, g.cfg.HeaderToken
	return c, nil
}

// flagSet is a command's FlagSet, printing its help text on -h.
func (g *global) flagSet(name, help string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(g.stderr)
	fs.BoolVar(&g.verbose, "v", g.verbose, "verbose (also a global flag)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(g.stderr, strings.TrimSpace(help))
		_, _ = fmt.Fprintln(g.stderr, "\nflags:")
		fs.PrintDefaults()
	}
	return fs
}

// parse parses a command's flags, allowing them after its positional
// arguments too, and returns the positionals.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, helpOrUsage(err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// listFlag collects a repeatable flag.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }
