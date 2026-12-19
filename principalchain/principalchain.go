// Package principalchain is borg's implementation of bcommon
// principal.Chain: an organization of one, minted, admitted to, closed and
// read on version 2, through borg's engine (internal/engine2), its journal
// (internal/state2), its reader and its host client.
//
// The sealed index (spec 14) is here too: Mint makes the index group, its
// members the root's custody key and the device; Admit adds each device to
// it in the current epoch; Commit seals pages under the epoch key, which a
// device opens from its own wrap, and commits them in a step it signs.
package principalchain

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"

	"github.com/lightwebinc/bcommon/contextkey"
	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/principal"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/hostclient"
	"github.com/lightwebinc/borg/internal/engine2"
	"github.com/lightwebinc/borg/internal/state2"
	"github.com/lightwebinc/borg/reader"
)

// ErrWaiting is a token the network took that the hosts get once it
// mines (they admit a token only with its own proof). Mint, Admit, Close
// and Commit count such a token as sent and return success: the token is
// journaled, and building it again would only conflict with it. Resend
// answers ErrWaiting (errors.Is) while one waits, and sends it once it
// is mined. While this journal holds a token of an organization the hosts
// have not taken, Admit, Close and Commit on it answer ErrWaiting and
// build nothing: the hosts read the chain as it was before that token.
var ErrWaiting = engine2.ErrUnmined

// sent is SendToken's answer with a token waiting for its block counted
// as sent.
func sent(err error) error {
	if errors.Is(err, ErrWaiting) {
		return nil
	}
	return err
}

// Name is the organization name a principal's chain carries.
const Name = "principal"

// GrantYears is how long a device grant runs.
const GrantYears = 10

// Funder pays fees: one input and the script its change goes back to
// (bcommon purse or a pool).
type Funder interface {
	Fee(ctx context.Context) (mint.Input, *script.Script, error)
}

// Net is where transactions go and the chain's views come from:
// *netadapter.Net in service.
type Net = engine2.Net

// TxStatus is what Net says of a transaction.
type TxStatus = engine2.TxStatus

// Options make a Chain.
type Options struct {
	// Journal is the home spine's file, in the application home.
	Journal string
	Funder  Funder
	Fees    mint.Fees
	Net     Net
	// Hosts are independent hosts (hostclient.Clients); Min of them must
	// answer an origins question (zero is principal.MinHosts).
	Hosts []*hostclient.Client
	Min   int
	// Headers and Spends are the reader's own.
	Headers reader.Headers
	Spends  reader.Spends
	// Notify hears what the engine did on its own.
	Notify func(engine2.Notice)
	// Now is the clock for record times; nil is time.Now.
	Now func() time.Time
}

// Chain implements principal.Chain.
type Chain struct {
	o Options
	e *engine2.Engine
	j *state2.Journal

	mu   sync.Mutex
	keys map[string]*engine2.Keys // root keys seen, by public key hex, for rebuilds
}

var _ principal.Chain = (*Chain)(nil)

// New opens the journal and makes the engine.
func New(o Options) (*Chain, error) {
	if o.Journal == "" || o.Net == nil || o.Funder == nil || o.Headers == nil || o.Spends == nil {
		return nil, errors.New("principalchain: a journal, a net, a funder, headers and spends are required")
	}
	j, err := state2.Open(o.Journal)
	if err != nil {
		return nil, err
	}
	c := &Chain{o: o, j: j, keys: map[string]*engine2.Keys{}}
	c.e = &engine2.Engine{Builder: engine2.Builder{Fees: o.Fees, Funder: o.Funder}, J: j, Net: o.Net,
		Notify: o.Notify, Tip: c.Height, Rebuild: c.rebuild, Carrier: c.carrier}
	return c, nil
}

// carrier is a carrier of [hall, origin] from the first host that answers
// it, its tree attached (a group record's predecessor, for its submission).
func (c *Chain) carrier(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, txid [32]byte) (*transaction.Transaction, error) {
	var errs []error
	for _, h := range c.o.Hosts {
		tx, err := h.ForHall(hall).Carrier(ctx, hall, origin, txid)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if tx != nil && borgrec.Txid(tx) == txid {
			return tx, nil
		}
	}
	return nil, errors.Join(errs...)
}

// Journal is the home spine's journal: a fee funder reads its own spends
// from it.
func (c *Chain) Journal() *state2.Journal { return c.j }

// Shut closes the journal.
func (c *Chain) Shut() error { return c.j.Close() }

// Resend sends what the journal holds unsent (after a crash, or a token
// waiting for its block: ErrWaiting until it mines), and Confirm runs the
// confirmation pass: a service calls both now and then.
func (c *Chain) Resend(ctx context.Context) error { return c.e.Resend(ctx) }

// Confirm is the engine's confirmation pass.
func (c *Chain) Confirm(ctx context.Context) (int, error) { return c.e.Confirm(ctx) }

// Waiting is the tokens this journal holds that the hosts have not yet
// taken: unsent, waiting for their block, or mined and not yet hosted.
// Until they are taken the hosts read the chain as it was before them.
func (c *Chain) Waiting() []state2.Entry {
	var out []state2.Entry
	for _, e := range c.j.Unsent() {
		if e.Kind == state2.KindToken {
			out = append(out, e)
		}
	}
	return out
}

// waitingOn is ErrWaiting when this journal holds a token of [hall,
// origin] the hosts have not yet taken. The hosts' view lags it: a token
// built on what they read now would spend the same parent as the one
// waiting, and lose to it.
func (c *Chain) waitingOn(hall string, origin [borgrec.OriginLen]byte) error {
	o := hex.EncodeToString(origin[:])
	for _, e := range c.Waiting() {
		if e.Hall == hall && e.Origin == o {
			return fmt.Errorf("principalchain: token %s of %s %s: %w", e.Txid, hall, o, ErrWaiting)
		}
	}
	return nil
}

// spareChainTree is a live chain tree of rk in this journal whose origin
// output no live entry spends.
func (c *Chain) spareChainTree(rk *engine2.Keys) (*transaction.Transaction, bool) {
	spent := map[string]bool{}
	for _, e := range c.j.List(func(e state2.Entry) bool { return e.Status != state2.Void && e.Hex != "" }) {
		if _, tx, ok := c.j.Get(e.Txid); ok && tx != nil {
			for _, in := range tx.Inputs {
				if in.SourceTXID != nil {
					spent[fmt.Sprintf("%s:%d", in.SourceTXID, in.SourceTxOutIndex)] = true
				}
			}
		}
	}
	for _, e := range c.j.Trees("chain:" + hex.EncodeToString(rk.Pub())) {
		if _, tx, ok := c.j.Get(e.Txid); ok && tx != nil && !spent[e.Txid+":0"] {
			return tx, true
		}
	}
	return nil, false
}

// minted is the origin of a seq 0 token of root in hall that this journal
// holds and the hosts have not yet taken: a mint already made, which a
// second Mint returns instead of paying for another.
func (c *Chain) minted(hall string, root []byte) (principal.Origin, bool) {
	for _, e := range c.Waiting() {
		if e.Hall != hall || e.Seq != 0 {
			continue
		}
		_, tx, ok := c.j.Get(e.Txid)
		if !ok || tx == nil || len(tx.Outputs) == 0 || tx.Outputs[0].LockingScript == nil {
			continue
		}
		t, err := borgrec.ReadTokenScript(*tx.Outputs[0].LockingScript)
		if err != nil || !bytes.Equal(t.Org.Org, root) {
			continue
		}
		o, err := principal.ParseOrigin(e.Origin)
		if err != nil {
			continue
		}
		return o, true
	}
	return principal.Origin{}, false
}

func (c *Chain) min() int {
	if c.o.Min <= 0 {
		return principal.MinHosts
	}
	return c.o.Min
}

func (c *Chain) now() time.Time {
	if c.o.Now != nil {
		return c.o.Now()
	}
	return time.Now()
}

// rootKeys is the engine's keys for a context key, kept for rebuilds. The
// key's wallet signs, encrypts and decrypts whenever it has one (BRC-100
// calls: the key stays in it); Private serves only a key made without one.
func (c *Chain) rootKeys(k *contextkey.Key) (*engine2.Keys, error) {
	if k == nil || k.Public == nil {
		return nil, errors.New("principalchain: no root key")
	}
	var ks *engine2.Keys
	var err error
	if k.Wallet != nil {
		ks = &engine2.Keys{W: k.Wallet, Originator: "borg", Identity: k.Public}
	} else if k.Private != nil {
		ks, err = engine2.FromPrivate(k.Private)
	} else {
		err = errors.New("principalchain: the root key has neither a private key nor a wallet")
	}
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(ks.Pub(), k.Public.Compressed()) {
		return nil, errors.New("principalchain: the root key's wallet answers another key")
	}
	c.hold(ks)
	return ks, nil
}

// Hold keeps keys for rebuilds before anything is sent: the root key (a
// wallet or a private key) and device keys. Resend rebuilds a journaled
// token whose parent was replaced (a twin adopted) with the keys that
// signed it; one this process has not seen waits (errNoKey). A process
// that resends before it mints, admits or commits (borg's index verbs)
// holds its keys first, or such a token would wait for ever. A nil root
// is skipped.
func (c *Chain) Hold(root *contextkey.Key, devices ...*ec.PrivateKey) error {
	if root != nil {
		if _, err := c.rootKeys(root); err != nil {
			return err
		}
	}
	for _, d := range devices {
		if d == nil {
			continue
		}
		dk, err := engine2.FromPrivate(d)
		if err != nil {
			return err
		}
		c.hold(dk)
	}
	return nil
}

// hold keeps ks for rebuilds.
func (c *Chain) hold(ks *engine2.Keys) {
	c.mu.Lock()
	c.keys[hex.EncodeToString(ks.Pub())] = ks
	c.mu.Unlock()
}

// Height is the reader's header tip.
func (c *Chain) Height(ctx context.Context) (uint32, error) { return c.o.Headers.CurrentHeight(ctx) }

func (c *Chain) reader(hall string) *reader.Reader {
	hs := make([]reader.Host, len(c.o.Hosts))
	for i, h := range c.o.Hosts {
		hs[i] = h.ForHall(hall)
	}
	return &reader.Reader{Hosts: hs, Spends: c.o.Spends, Headers: c.o.Headers}
}

func (c *Chain) read(ctx context.Context, hall string, origin principal.Origin) (*reader.Org, error) {
	org, err := c.reader(hall).Read(ctx, hall, [borgrec.OriginLen]byte(origin))
	if err != nil {
		return nil, err
	}
	if org.Walk == nil || org.Walk.TipOrg == nil || org.Sets == nil {
		return nil, fmt.Errorf("%w: %s %s", ErrNoState, hall, origin)
	}
	return org, nil
}

// ErrNoState is an organization the reader walked to no verified state:
// on a token not yet mined, as a rule.
var ErrNoState = errors.New("principalchain: no verified state")

// tx is a transaction of hall: from the journal when this home built it,
// else from the first host holding it, its txid checked.
func (c *Chain) tx(ctx context.Context, hall string, txid [32]byte) (*transaction.Transaction, error) {
	if _, t, ok := c.j.Get(chainhash.Hash(txid).String()); ok && t != nil {
		return t, nil
	}
	if t, err := c.o.Net.Transaction(ctx, chainhash.Hash(txid)); err == nil && t != nil {
		return t, nil
	}
	var errs []error
	for _, h := range c.o.Hosts {
		ts, err := h.ForHall(hall).Transactions(ctx, [][32]byte{txid})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, t := range ts {
			if borgrec.Txid(t) == txid {
				return t, nil
			}
		}
	}
	return nil, fmt.Errorf("principalchain: transaction %x not found: %w", txid, errors.Join(errs...))
}

// Origins asks every host for the chains under root in hall and reads
// each one named. Hosts is the hosts whose answer is the union: a host
// that withholds a chain is not counted as answering alike.
func (c *Chain) Origins(ctx context.Context, hall string, root, device *ec.PublicKey) (principal.Answer, error) {
	if root == nil {
		return principal.Answer{}, errors.New("principalchain: no root key")
	}
	var sets []map[[borgrec.OriginLen]byte]bool
	union := map[[borgrec.OriginLen]byte]bool{}
	var errs []error
	for _, h := range c.o.Hosts {
		os, err := h.Origins(ctx, hall, root.Compressed())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s := map[[borgrec.OriginLen]byte]bool{}
		for _, o := range os {
			s[o], union[o] = true, true
		}
		sets = append(sets, s)
	}
	if len(sets) < c.min() {
		return principal.Answer{}, fmt.Errorf("%w: %d of %d answered: %w", hostclient.ErrFewHosts, len(sets), c.min(), errors.Join(errs...))
	}
	alike := 0
	for _, s := range sets {
		if len(s) == len(union) {
			alike++
		}
	}
	origins := make([][borgrec.OriginLen]byte, 0, len(union))
	for o := range union {
		origins = append(origins, o)
	}
	sort.Slice(origins, func(i, j int) bool { return bytes.Compare(origins[i][:], origins[j][:]) < 0 })
	ans := principal.Answer{Hosts: alike}
	// Each origin is a host's hint: read whole, and kept only when its
	// tip names root. One that does not read, or names another root, is
	// left out with a note; it never fails the others.
	for _, o := range origins {
		org, err := c.read(ctx, hall, principal.Origin(o))
		if errors.Is(err, reader.ErrNoOrg) {
			continue // a hint that names nothing
		}
		if err == nil && !bytes.Equal(org.Walk.TipOrg.Org, root.Compressed()) {
			err = fmt.Errorf("%w: %x", ErrOtherRoot, o)
		}
		var cand principal.Candidate
		if err == nil {
			cand, err = c.candidate(ctx, org, device)
		}
		if err != nil {
			c.note(hex.EncodeToString(o[:]), err)
			continue
		}
		ans.Candidates = append(ans.Candidates, cand)
	}
	return ans, nil
}

// ErrOtherRoot is an origin a host named under root whose chain another
// root holds.
var ErrOtherRoot = errors.New("principalchain: the chain's root is another key")

// note tells Options.Notify of an origin left out ("origin").
func (c *Chain) note(origin string, err error) {
	if c.o.Notify != nil {
		c.o.Notify(engine2.Notice{What: "origin", Kind: "origin", Txid: origin, Err: err})
	}
}

func (c *Chain) candidate(ctx context.Context, org *reader.Org, device *ec.PublicKey) (principal.Candidate, error) {
	tip := org.Walk.TipOrg
	st := org.Sets.State
	cand := principal.Candidate{
		Origin:  principal.Origin(org.Origin),
		Members: len(st[borgrec.SetRoll].Entries()),
		Tokens:  len(org.Walk.Spine) + len(org.Walk.Steps),
	}
	empty := true
	for k := range st {
		empty = empty && len(st[k].Entries()) == 0
	}
	cand.Closed = tip.IsRoot() && len(tip.Signers) == 0 && empty
	cand.FirstUse = !cand.Closed && cand.Tokens == 1 && cand.Members == 1 && len(tip.Signers) == 1 &&
		len(st[borgrec.SetPolicy].Entries()) == 0 && len(st[borgrec.SetIndex].Entries()) == 0
	if device != nil {
		cand.HasDevice = engine2.Position(tip.Signers, device.Compressed()) > 0
	}
	s, err := c.o.Net.Status(ctx, chainhash.Hash(org.Walk.Spine[0]))
	if err != nil {
		return cand, err
	}
	if s.Mined && org.TipHeight >= s.Height {
		cand.Depth = org.TipHeight - s.Height + 1
	}
	return cand, nil
}

// grant issues and publishes a device grant under root, revocable by the
// funding output its carrier spends, and returns its roll entry.
func (c *Chain) grant(ctx context.Context, hall string, origin [borgrec.OriginLen]byte, rk *engine2.Keys, device *ec.PublicKey, opaque bool) (borgrec.Entry, error) {
	w, err := full(rk)
	if err != nil {
		return borgrec.Entry{}, err
	}
	tree, vout, err := c.e.NextOutput(ctx, rk)
	if err != nil {
		return borgrec.Entry{}, err
	}
	s := borgrec.GrantSpec{
		Hall: hall, Origin: origin, Subject: device,
		Revocation: borgrec.Outpoint(borgrec.Txid(tree), vout),
		Values:     map[string]string{"expiry": c.now().UTC().AddDate(GrantYears, 0, 0).Format(borgrec.ExpiryLayout), "scope": "member"},
		FieldKeys:  map[string][32]byte{}, FieldIVs: map[string][32]byte{}, KeyringIVs: map[string][32]byte{},
		Reveal: !opaque,
	}
	if _, err := rand.Read(s.Serial[:]); err != nil {
		return borgrec.Entry{}, err
	}
	for _, f := range borgrec.GrantFieldNames {
		var a, b, d [32]byte
		for _, x := range []*[32]byte{&a, &b, &d} {
			if _, err := rand.Read(x[:]); err != nil {
				return borgrec.Entry{}, err
			}
		}
		s.FieldKeys[f], s.FieldIVs[f], s.KeyringIVs[f] = a, b, d
	}
	g, err := borgrec.BuildGrantWallet(ctx, w, rk.Originator, s)
	if err != nil {
		return borgrec.Entry{}, err
	}
	rec, err := g.Encode()
	if err != nil {
		return borgrec.Entry{}, err
	}
	ctr, err := c.e.PublishOn(ctx, hall, origin, rk, rec, tree, vout)
	if err != nil && !errors.Is(err, engine2.ErrPending) {
		return borgrec.Entry{}, err
	}
	cr, err := borgrec.CheckCarrierTx(ctr, tree)
	if err != nil {
		return borgrec.Entry{}, err
	}
	k, ent, ok := cr.Entry()
	if !ok || k != borgrec.SetRoll {
		return borgrec.Entry{}, errors.New("principalchain: the grant carrier commits to no roll entry")
	}
	return ent, nil
}

// Mint makes the chain tree, a device grant, and the seq 0 token: opaque,
// the recovery key, the device its one signer with DevicePermissions,
// quorum 1, the grant on the roll, and the index group (custody key and
// device) on the groups set; the device holds the group's permission.
func (c *Chain) Mint(ctx context.Context, m principal.Mint) (principal.Origin, error) {
	if m.Device == nil || m.Recovery == nil {
		return principal.Origin{}, errors.New("principalchain: mint needs a device and a recovery key")
	}
	rk, err := c.rootKeys(m.Root)
	if err != nil {
		return principal.Origin{}, err
	}
	if o, ok := c.minted(m.Hall, rk.Pub()); ok {
		return o, nil
	}
	// A chain tree an earlier Mint left with no token on it (it failed
	// after the tree) is used again rather than paid for twice. A tree the
	// node did not take yet (its fee coin not yet there: "missing inputs")
	// is journaled, and Resend sends it: the mint goes on, on it.
	ctree, ok := c.spareChainTree(rk)
	if !ok {
		if ctree, err = c.e.ChainTree(ctx, rk, 1); err != nil && !errors.Is(err, engine2.ErrUnsent) {
			return principal.Origin{}, err
		}
	}
	origin := borgrec.Outpoint(borgrec.Txid(ctree), 0)
	ent, err := c.grant(ctx, m.Hall, origin, rk, m.Device, true)
	if err != nil {
		return principal.Origin{}, err
	}
	gid, gent, err := c.newIndexGroup(ctx, m.Hall, origin, rk, m.Device)
	if err != nil {
		return principal.Origin{}, err
	}
	o := engine2.FirstRecord{Hall: m.Hall, Name: Name, Root: rk.Pub(), Recovery: m.Recovery.Compressed(),
		Signers: engine2.Signers(devicePerms(gid), m.Device.Compressed()), Quorum: 1, Opaque: true,
		Created: uint64(c.now().Unix()), Origin: origin}.Org() //nolint:gosec // a time after 1970
	var l engine2.Lists
	l.Put(borgrec.SetRoll, ent)
	l.Put(borgrec.SetGroups, gent)
	if _, err := l.Apply(o, [4]borgrec.State{}); err != nil {
		return principal.Origin{}, err
	}
	first, err := c.e.First(ctx, rk, ctree, 0, o)
	if err != nil {
		return principal.Origin{}, err
	}
	// The seq 0 token spends only its own fresh tree, so no other token
	// races it: one the node did not take yet (its tree not there yet) is
	// as sent as one waiting for its block. Resend sends it.
	if err := sent(c.e.SendToken(ctx, m.Hall, origin, first, ctree)); err != nil && !errors.Is(err, engine2.ErrUnsent) {
		return principal.Origin{}, err
	}
	return principal.Origin(origin), nil
}

// tipAndAnchor is the organization's tip and latest root token.
func (c *Chain) tipAndAnchor(ctx context.Context, org *reader.Org) (tip, anchor *transaction.Transaction, err error) {
	if tip, err = c.tx(ctx, org.Hall, org.Walk.Tip); err != nil {
		return nil, nil, err
	}
	if anchor, err = c.tx(ctx, org.Hall, org.Walk.Root()); err != nil {
		return nil, nil, err
	}
	return tip, anchor, nil
}

// rootStep sends the root token o, built on the tip by root.
func (c *Chain) rootStep(ctx context.Context, org *reader.Org, rk *engine2.Keys, tip, anchor *transaction.Transaction, o *borgrec.Org) error {
	rs, err := c.e.RootStep(ctx, rk, rk, tip, org.Walk.TipOrg, anchor, o)
	if err != nil {
		return err
	}
	return sent(c.e.SendToken(ctx, org.Hall, org.Origin, rs, tip, anchor))
}

// Admit names device a signer with DevicePermissions and grants it, in one
// root token by root. A device already a signer is left as it is.
func (c *Chain) Admit(ctx context.Context, hall string, origin principal.Origin, root *contextkey.Key, device *ec.PublicKey) error {
	if device == nil {
		return errors.New("principalchain: no device")
	}
	rk, err := c.rootKeys(root)
	if err != nil {
		return err
	}
	if err := c.waitingOn(hall, origin); err != nil {
		return err
	}
	org, err := c.read(ctx, hall, origin)
	if err != nil {
		return err
	}
	parent := org.Walk.TipOrg
	if engine2.Position(parent.Signers, device.Compressed()) > 0 {
		return nil
	}
	tip, anchor, err := c.tipAndAnchor(ctx, org)
	if err != nil {
		return err
	}
	ent, err := c.grant(ctx, hall, org.Origin, rk, device, parent.Opaque)
	if err != nil {
		return err
	}
	gid, gent, joined, err := c.joinIndexGroup(ctx, org, rk, device)
	if err != nil {
		return err
	}
	o := engine2.NextRoot(tip, parent, borgrec.Txid(tip), borgrec.ByRoot)
	o.Signers = append(append([]borgrec.Signer(nil), parent.Signers...), engine2.Signers(devicePerms(gid), device.Compressed())...)
	sort.Slice(o.Signers, func(i, j int) bool { return bytes.Compare(o.Signers[i].Key, o.Signers[j].Key) < 0 })
	if o.Quorum == 0 {
		o.Quorum = 1
	}
	var l engine2.Lists
	l.Put(borgrec.SetRoll, ent)
	if joined {
		l.Put(borgrec.SetGroups, gent)
	}
	if _, err := l.Apply(o, org.Sets.State); err != nil {
		return err
	}
	return c.rootStep(ctx, org, rk, tip, anchor, o)
}

// Close spends the chain to a root token with no signers and every set
// empty.
func (c *Chain) Close(ctx context.Context, hall string, origin principal.Origin, root *contextkey.Key) error {
	rk, err := c.rootKeys(root)
	if err != nil {
		return err
	}
	if err := c.waitingOn(hall, origin); err != nil {
		return err
	}
	org, err := c.read(ctx, hall, origin)
	if err != nil {
		return err
	}
	tip, anchor, err := c.tipAndAnchor(ctx, org)
	if err != nil {
		return err
	}
	o, err := engine2.CloseRecord(tip, org.Walk.TipOrg, org.Sets.State)
	if err != nil {
		return err
	}
	return c.rootStep(ctx, org, rk, tip, anchor, o)
}

// Position is device's place among the tip's signers, from 0.
func (c *Chain) Position(ctx context.Context, hall string, origin principal.Origin, device *ec.PublicKey) (int, bool, error) {
	org, err := c.read(ctx, hall, origin)
	if err != nil {
		return 0, false, err
	}
	p := engine2.Position(org.Walk.TipOrg.Signers, device.Compressed())
	if p == 0 {
		return 0, false, nil
	}
	return int(p - 1), true, nil //nolint:gosec // at most 8 signers
}

// Root is the organization's root key, as its tip names it.
func (c *Chain) Root(ctx context.Context, hall string, origin principal.Origin) (*ec.PublicKey, error) {
	org, err := c.read(ctx, hall, origin)
	if err != nil {
		return nil, err
	}
	return ec.PublicKeyFromBytes(org.Walk.TipOrg.Org)
}

// errNoKey is a rebuild whose root key this process has not seen: it waits
// for the next call that brings it.
var errNoKey = errors.New("principalchain: the root key for this rebuild is not held")

// rebuild is the engine's Rebuilder: a root token (Admit, Close) built
// again by the same root on its replaced parents, or a step (Commit) by
// the same devices on its replaced parent. A key this process does not
// hold is a passing error: it waits.
func (c *Chain) rebuild(ctx context.Context, _ state2.Entry, old *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
	ot, err := borgrec.ReadTokenScript(*old.Outputs[0].LockingScript)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", engine2.ErrRebuild, err)
	}
	if !ot.Org.IsRoot() && ot.Org.Seq > 0 {
		return c.rebuildStep(ctx, ot.Org, old, parents)
	}
	if !ot.Org.IsRoot() || ot.Org.IsRecovery() || ot.Org.Seq == 0 || len(old.Inputs) < 3 {
		return nil, nil, fmt.Errorf("%w: only a root step or a step is rebuilt here", engine2.ErrRebuild)
	}
	c.mu.Lock()
	rk := c.keys[hex.EncodeToString(ot.Org.Org)]
	c.mu.Unlock()
	if rk == nil {
		return nil, nil, errNoKey
	}
	in := func(i int) (*transaction.Transaction, error) {
		id := *old.Inputs[i].SourceTXID
		if p, ok := parents[id]; ok {
			return p, nil
		}
		return c.tx(ctx, ot.Org.Hall, [32]byte(id))
	}
	p, err := in(0)
	if err != nil {
		return nil, nil, err
	}
	a, err := in(1)
	if err != nil {
		return nil, nil, err
	}
	pt, err := borgrec.ReadTokenScript(*p.Outputs[0].LockingScript)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: the parent: %v", engine2.ErrRebuild, err)
	}
	nr := *ot.Org
	nr.Prev = borgrec.Txid(p)
	if b, ok := parents[chainhash.Hash(nr.Base)]; ok {
		nr.Base = borgrec.Txid(b)
	}
	tx, err := c.e.RootStep(ctx, rk, rk, p, pt.Org, a, &nr)
	if err != nil {
		return nil, nil, err
	}
	return tx, []*transaction.Transaction{p, a}, nil
}

// rebuildStep is the step o (old) again on its replaced parent, signed by
// the same signers.
func (c *Chain) rebuildStep(ctx context.Context, o *borgrec.Org, old *transaction.Transaction, parents map[chainhash.Hash]*transaction.Transaction) (*transaction.Transaction, []*transaction.Transaction, error) {
	id := *old.Inputs[0].SourceTXID
	p, ok := parents[id]
	if !ok {
		var err error
		if p, err = c.tx(ctx, o.Hall, [32]byte(id)); err != nil {
			return nil, nil, err
		}
	}
	pt, err := borgrec.ReadTokenScript(*p.Outputs[0].LockingScript)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: the parent: %v", engine2.ErrRebuild, err)
	}
	keys := make([]*engine2.Keys, len(o.By))
	c.mu.Lock()
	for i, by := range o.By {
		if by == 0 || int(by) > len(pt.Org.Signers) {
			c.mu.Unlock()
			return nil, nil, fmt.Errorf("%w: no signer at %d", engine2.ErrRebuild, by)
		}
		keys[i] = c.keys[hex.EncodeToString(pt.Org.Signers[by-1].Key)]
	}
	c.mu.Unlock()
	for _, k := range keys {
		if k == nil {
			return nil, nil, errNoKey
		}
	}
	nr := *o
	nr.Prev, nr.Base = borgrec.Txid(p), borgrec.Txid(p)
	tx, err := c.e.Step(ctx, p, pt.Org, &nr, keys...)
	if err != nil {
		return nil, nil, err
	}
	return tx, []*transaction.Transaction{p}, nil
}
