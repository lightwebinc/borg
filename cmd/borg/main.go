// Command borg runs an organization of version 2 ([hall, origin],
// docs/spec.md) from a home: the organization's chain, its roll of BRC-52
// grants, its signers and its groups, through borg's engine
// (internal/engine2). It holds no key: the root key is the identity key of
// a BRC-100 wallet, every signature, wrap and fee payment is a wallet call.
// It reads back through borg's reader, which checks every host answer
// against the home's own headers and spend source.
//
// Exit codes: 0 done; 1 refused (the evidence or a rule refuses what was
// asked); 2 usage, configuration, local or transport error; 3 incomplete
// (sent, not yet seen back, or not yet taken by the network). docs/usage.md is the reference.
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

	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/reader"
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

the home:
  init                          create the home: its settings and its journal;
                                takes the global flags it should keep
  hall new <name>               a hall: <name>_<random suffix> and its topic
  confirm                       send what the journal holds unsent, and confirm
                                what was sent; run it now and then
  fees return [-yes]            pay the unspent fee coins back to the wallet
                                (BRC-29); -redeliver TXID hands one over again

the organization (the wallet's identity key is its root):
  org create <name>             the chain's first token; opaque unless -public;
                                -recovery KEY names the recovery key
  org show                      the organization as the reader verifies it
  org add <key>... -group G     grant each key and add it to group G: a new
                                epoch, its key wrapped to every member
  org remove <key>... [-group G]
                                leave group G (a new epoch); without -group,
                                leave every group and the roll
  group create <name> [-member KEY]...
                                a group with a fresh epoch key
  group list                    the organization's groups
  group rotate <group> | -all   a new epoch with the same members; -all after
                                a handover or a recovery
  group replace <group> [-member KEY]...
                                fork the group: its tip record is replaced by one
                                of a higher epoch
  device pair <key> | -device-wallet URL [-group G]...
                                grant a device, name it a signer, add it to groups
  device out <key>              put a device out: signer, groups and roll
  org due [-within DUR] [-apply]
                                grants expired or expiring; -apply takes each
                                member whose grants all expired out of every
                                group and off the roll: run it from a timer
  org resume [-base TXID] [-drop-signer KEY]...
                                the root takes back a halted chain, or drops steps
  org recover -recovery-wallet URL [-from TXID] [-to-wallet URL] [-new-recovery KEY]
                                a recovery token: recover-to-self, or to a new root
  org handover -to-wallet URL   the root moves to another wallet's key
  org use [-yes] <origin>       on a device's home: the organization it signs for
  org step -drop-signer KEY...  on a device's home: a signer's step dropping
                                signers (itself too), within borg/drop/signer
  org halt -confirm HALT        on a device's home: spend the tip's token
                                output to no token (quorum 1); the root resumes
  signer add <key> -permission P...
                                name a signer (quorum 1); refused without a
                                recovery key
  signer drop <key>             a signer no more
  role define <role> -permission P...
                                a role and the permissions it carries
  bind <role> -to KEY|GROUP | -to-org HALL:ORIGIN[:GROUP] [-expiry DUR] [-permission P]...
                                bind a role to a key or group, or to another
                                organization's members (another hall too)
  unbind <commitment>           take a policy record off the set
  policy list                   the policy set as the reader verifies it
  index show|step -app-home DIR [-name N]
                                an app's principal (bcommon): one step on the
                                grid (find, mint or join; commit when due)
  index record -app-home DIR -app A -unit U -key KEY -label L
                                queue a unit for the sealed index
  index pair "<hall> <origin>" -app-home DIR
                                a device joins another's index; prints its key
  index admit <device key> -app-home DIR
                                on the root's device: admit a paired device
  index confirm -app-home DIR   send what the spine holds unsent, confirm what
                                was sent (every index verb does this first)
  close -confirm CLOSE          close the chain: no signers, every set empty

  version                       print the version

global flags:
  -home DIR           the home (default $BORG_HOME, else ~/.borg)
  -take-lease         move the home's lease to this host: one host uses a
                      home at a time
  -hall HALL          the hall <name>_<suffix> (default: the home's)
  -wallet URL         the BRC-100 wallet (jsonwallet: BSV Desktop or a
                      wallet service); default http://localhost:3321
  -hosts URLS         overlay hosts, comma separated (two or more)
  -min N              the hosts that must take a submission (default 2)
  -chain SPEC         the chain view: asset:URL, woc:main, ... (nodeapi)
  -header-url SPEC    the header source every proof is checked against
  -network NET        the header source's network: main, test or regtest
  -settle URLS        nodes a transaction is broadcast to: rpc:URL, comma
                      separated
  -fee-amount N       satoshis one wallet payment for fees brings in
                      (default 2000)
  -timeout DUR        per request (default 30s)
  -devchain           a home on a local devchain: its native header source
                      is trusted through the devchain's asset API
  -v                  verbose

Run 'borg <command> -h' for a command's flags.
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

// unmined is the message of a token the network took and the hosts get
// once it mines (engine2.ErrUnmined).
const unmined = "sent; the hosts take the token once it mines: run borg confirm after the next block"

// sentToken splits SendToken's answer: a token held for its block is
// sent (wait is set), anything else is err.
func sentToken(err error) (wait bool, _ error) {
	if errors.Is(err, engine2.ErrUnmined) {
		return true, nil
	}
	return false, err
}

func incomplete(format string, args ...any) error {
	return &exitError{exitIncomplete, fmt.Sprintf(format, args...)}
}

// helpOrUsage answers a flag-parsing failure: a help request exits 0.
func helpOrUsage(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return &exitError{exitOK, ""}
	}
	return &exitError{exitUsage, ""}
}

// global is the command line's shared state.
type global struct {
	flags   settings
	set     map[string]bool // global flags given on this command line
	verbose bool
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
	getenv  func(string) string
}

// say writes a note to standard error.
func (g *global) say(format string, args ...any) {
	_, _ = fmt.Fprintf(g.stderr, format+"\n", args...)
}

func (g *global) out(format string, args ...any) {
	_, _ = fmt.Fprintf(g.stdout, format+"\n", args...)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}

// run is the command line with its streams: what the tests call.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	g := &global{stdin: stdin, stdout: stdout, stderr: stderr, getenv: getenv, set: map[string]bool{}}
	fs := flag.NewFlagSet("borg", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, usageText) }
	g.flags.bind(fs)
	fs.BoolVar(&g.verbose, "v", false, "verbose")
	if err := fs.Parse(args); err != nil {
		return code(g, helpOrUsage(err))
	}
	fs.Visit(func(f *flag.Flag) { g.set[f.Name] = true })
	rest := fs.Args()
	if len(rest) == 0 {
		_, _ = io.WriteString(stderr, usageText)
		return exitUsage
	}
	return code(g, dispatch(ctx, g, rest[0], rest[1:]))
}

func code(g *global, err error) int {
	if err == nil {
		return exitOK
	}
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.msg != "" {
			g.say("borg: %s", ee.msg)
		}
		return ee.code
	}
	g.say("borg: %v", err)
	if errors.Is(err, engine2.ErrUnsent) {
		return exitIncomplete
	}
	if c, ok := readExit(err); ok {
		return c
	}
	return exitUsage
}

// readExit is the exit code of a reader error, ok when err is one. A read
// that lacks only what the next block or the hosts catching up gives
// (reader.ErrNotYet: a token not yet mined or deep, a spend the node
// still holds) is incomplete: run again after the next block. Headers or
// a spend source that did not answer is a transport error. Evidence that
// refuses (a rollback, a proof that fails against the headers, a spender
// of another chain or one that does not spend what it is named for) is
// refused: waiting does not mend it, and it must never read as a wait.
func readExit(err error) (int, bool) {
	switch {
	case errors.Is(err, reader.ErrNotYet):
		return exitIncomplete, true
	case errors.Is(err, reader.ErrNoAnswer):
		return exitUsage, true
	case errors.Is(err, reader.ErrRollback), errors.Is(err, reader.ErrUnverified):
		return exitRefused, true
	}
	return 0, false
}

func dispatch(ctx context.Context, g *global, cmd string, args []string) error {
	sub := func() (string, []string) {
		if len(args) == 0 {
			return "", nil
		}
		return args[0], args[1:]
	}
	switch cmd {
	case "version":
		g.out("borg %s", version)
		return nil
	case "help", "-h", "-help", "--help":
		_, _ = io.WriteString(g.stdout, usageText)
		return nil
	case "init":
		return cmdInit(ctx, g, args)
	case "confirm":
		return cmdConfirm(ctx, g, args)
	case "fees":
		s, rest := sub()
		if s == "return" {
			return cmdFeesReturn(ctx, g, rest)
		}
	case "hall":
		s, rest := sub()
		if s == "new" {
			return cmdHallNew(g, rest)
		}
	case "org":
		s, rest := sub()
		switch s {
		case "create":
			return cmdOrgCreate(ctx, g, rest)
		case "show":
			return cmdOrgShow(ctx, g, rest)
		case "add":
			return cmdOrgAdd(ctx, g, rest)
		case "remove":
			return cmdOrgRemove(ctx, g, rest)
		case "resume":
			return cmdOrgResume(ctx, g, rest)
		case "recover":
			return cmdOrgRecover(ctx, g, rest)
		case "handover":
			return cmdOrgHandover(ctx, g, rest)
		case "use":
			return cmdOrgUse(ctx, g, rest)
		case "step":
			return cmdOrgStep(ctx, g, rest)
		case "halt":
			return cmdOrgHalt(ctx, g, rest)
		case "due":
			return cmdOrgDue(ctx, g, rest)
		}
	case "group":
		s, rest := sub()
		switch s {
		case "create":
			return cmdGroupCreate(ctx, g, rest)
		case "list":
			return cmdGroupList(ctx, g, rest)
		case "rotate":
			return cmdGroupRotate(ctx, g, rest)
		case "replace":
			return cmdGroupReplace(ctx, g, rest)
		}
	case "device":
		s, rest := sub()
		switch s {
		case "pair":
			return cmdDevicePair(ctx, g, rest)
		case "out":
			return cmdDeviceOut(ctx, g, rest)
		}
	case "signer":
		s, rest := sub()
		switch s {
		case "add":
			return cmdSignerAdd(ctx, g, rest)
		case "drop":
			return cmdSignerDrop(ctx, g, rest)
		}
	case "role":
		s, rest := sub()
		if s == "define" {
			return cmdRoleDefine(ctx, g, rest)
		}
	case "index":
		s, rest := sub()
		switch s {
		case "step":
			return cmdIndexStep(ctx, g, rest, false)
		case "show":
			return cmdIndexStep(ctx, g, rest, true)
		case "record":
			return cmdIndexRecord(ctx, g, rest)
		case "pair":
			return cmdIndexPair(ctx, g, rest)
		case "admit":
			return cmdIndexAdmit(ctx, g, rest)
		case "confirm":
			return cmdIndexConfirm(ctx, g, rest)
		}
	case "bind":
		return cmdBind(ctx, g, args)
	case "unbind":
		return cmdUnbind(ctx, g, args)
	case "policy":
		s, rest := sub()
		if s == "list" {
			return cmdPolicyList(ctx, g, rest)
		}
	case "close":
		return cmdClose(ctx, g, args)
	default:
		return usage("unknown command %q; run borg -h", cmd)
	}
	return usage("borg %s: unknown or missing subcommand %q; run borg -h", cmd, strings.Join(args, " "))
}
