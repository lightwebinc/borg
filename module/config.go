// Package module is the borg overlay module in Go for version 2 of the
// contract: tm_borg_<name>_<suffix> for each configured hall and ls_borg
// for all of them, written to bcommon's engine-neutral contract
// (github.com/lightwebinc/bcommon/module) so that any Go overlay host that
// carries the adapter mounts it. The rules, the index and the questions
// are package index's (docs/host.md); this package is the seam: the topic
// managers raise every refusal, the lookup service indexes what the engine
// stores and answers from the index, hydrating each output from the
// engine's storage, the journal rebuilds the index at start, and ordered
// replay fills a hall from a sibling host (bcommon module.Replayer), never
// an unordered synchronization of unspent outputs.
//
// Configuration is read from the environment when the host calls the
// factory (docs/host.md): BORG_HALLS, BORG_STATE_DIR, BORG_HEADERS_URL
// (OVERLAY_CHAIN_TRACKER_URL when that is a native source),
// BORG_RETENTION_DAYS, BORG_MAX_BEEF, BORG_JOURNAL_SYNC_MS, and the terms
// route's: BORG_LISTEN, BORG_PRICES (no version 2 class is priceable),
// BORG_PAYEE_KEY, BORG_SESSIONS, BORG_SESSION_TTL, the handshake and
// response budgets, BORG_ARCADE_URL, BORG_ASSET_URL (also the chain source
// a replay reads a chain's first parent from), BORG_CHAIN, BORG_WOC_KEY
// and the BORG_ACCEPT_* rule. Every mistake is an error, and the host
// refuses to start.
package module

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"

	"github.com/lightwebinc/bcommon/headers"
	"github.com/lightwebinc/bcommon/termsroute"

	"github.com/lightwebinc/bcommon/chaintoken"

	"github.com/lightwebinc/borg/borgrec"
	"github.com/lightwebinc/borg/index"
)

// FloorDays is the retention floor of a committed carrier after it
// leaves its organization's state (docs/host.md, "Retention").
const FloorDays = 31

// The journal's group commit window (BORG_JOURNAL_SYNC_MS): lines are
// written at once and fsynced together this often, off the lookup
// service's lock; 0 fsyncs each line before the admission goes on, as the
// TypeScript module does. The default and the bound are a timed
// write-ahead log's usual ones.
const (
	DefaultJournalSyncMs = 100
	MaxJournalSyncMs     = 60_000
)

// Config is the module's configuration.
type Config struct {
	Halls         []string
	StateDir      string
	HeadersURL    string
	RetentionDays int
	MaxBEEF       int
	// JournalSync is the journal's group commit window; 0 syncs every
	// line.
	JournalSync time.Duration
	// Listen is the terms route's host:port; empty for none.
	Listen   string
	Prices   map[string]uint64
	PayeeKey *ec.PrivateKey
	Sessions termsroute.SessionBound
	Budget   termsroute.BudgetConfig
	Response termsroute.ResponseBudgetConfig
	Accept   termsroute.AcceptConfig
}

// Classes are the lookup classes as the route prices them: every one is
// free, because readers decide authority on them.
var Classes = func() []termsroute.PricedClass {
	out := make([]termsroute.PricedClass, len(index.Classes))
	for i, c := range index.Classes {
		out[i] = termsroute.PricedClass{Name: c, Free: true}
	}
	return out
}()

// ParseHalls parses BORG_HALLS: hall identifiers, once each.
func ParseHalls(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("BORG_HALLS is required: name each hall this host carries")
	}
	var out []string
	for _, e := range strings.Split(raw, ",") {
		h := strings.TrimSpace(e)
		if borgrec.CheckHall(h) != nil {
			return nil, fmt.Errorf("BORG_HALLS: %q is not a hall identifier <name>_<suffix>", h)
		}
		for _, x := range out {
			if x == h {
				return nil, fmt.Errorf("BORG_HALLS names %s twice", h)
			}
		}
		out = append(out, h)
	}
	return out, nil
}

var (
	digits  = regexp.MustCompile(`^[0-9]+$`)
	rateRE  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	payeeRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func integer(name, raw string, def, least int) (int, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if !digits.MatchString(v) || err != nil || n > termsroute.MaxSafe || int(n) < least {
		return 0, fmt.Errorf("%s: %q is not an integer of at least %d", name, raw, least)
	}
	return int(n), nil
}

// rate is a positive rate, decimals allowed, at most 1e6.
func rate(name, raw string, def float64) (float64, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if !rateRE.MatchString(v) || err != nil || !(f > 0) || f > 1e6 {
		return 0, fmt.Errorf("%s: %q is not a positive number of at most 1000000", name, raw)
	}
	return f, nil
}

// ParseConfig reads the whole configuration through getenv.
func ParseConfig(getenv func(string) string) (*Config, error) {
	halls, err := ParseHalls(getenv("BORG_HALLS"))
	if err != nil {
		return nil, err
	}
	c := &Config{Halls: halls, StateDir: getenv("BORG_STATE_DIR")}
	if c.StateDir == "" || !filepath.IsAbs(c.StateDir) {
		return nil, errors.New("BORG_STATE_DIR is required: an absolute directory kept for the host's life, where the journal lives")
	}
	src, err := headers.ModuleSource(getenv, "BORG_HEADERS_URL")
	if err != nil {
		return nil, err
	}
	c.HeadersURL = src
	ints := []struct {
		dst      *int
		name     string
		def, min int
	}{
		{&c.RetentionDays, "BORG_RETENTION_DAYS", FloorDays, FloorDays},
		{&c.MaxBEEF, "BORG_MAX_BEEF", chaintoken.DefaultMaxBEEF, chaintoken.DefaultMaxBEEF},
	}
	for _, x := range ints {
		if *x.dst, err = integer(x.name, getenv(x.name), x.def, x.min); err != nil {
			return nil, err
		}
	}
	syncMs, err := integer("BORG_JOURNAL_SYNC_MS", getenv("BORG_JOURNAL_SYNC_MS"), DefaultJournalSyncMs, 0)
	if err != nil {
		return nil, err
	}
	if syncMs > MaxJournalSyncMs {
		return nil, fmt.Errorf("BORG_JOURNAL_SYNC_MS: %d is over %d", syncMs, MaxJournalSyncMs)
	}
	c.JournalSync = time.Duration(syncMs) * time.Millisecond
	if c.Prices, err = termsroute.ParsePrices(getenv("BORG_PRICES"), Classes, "BORG_PRICES"); err != nil {
		return nil, err
	}
	maxSessions, err := integer("BORG_SESSIONS", getenv("BORG_SESSIONS"), termsroute.DefaultMaxSessions, 1)
	if err != nil {
		return nil, err
	}
	ttl, err := integer("BORG_SESSION_TTL", getenv("BORG_SESSION_TTL"), termsroute.DefaultSessionTTL, 1)
	if err != nil {
		return nil, err
	}
	c.Sessions = termsroute.SessionBound{Max: maxSessions, TTL: time.Duration(ttl) * time.Second}
	c.Budget = termsroute.DefaultBudget
	if c.Budget.PerSec, err = rate("BORG_HANDSHAKES_PER_SEC", getenv("BORG_HANDSHAKES_PER_SEC"), termsroute.DefaultBudget.PerSec); err != nil {
		return nil, err
	}
	if c.Budget.Burst, err = integer("BORG_HANDSHAKE_BURST", getenv("BORG_HANDSHAKE_BURST"), termsroute.DefaultBudget.Burst, 1); err != nil {
		return nil, err
	}
	if c.Budget.PerAddressPerSec, err = rate("BORG_HANDSHAKES_PER_ADDR_PER_SEC", getenv("BORG_HANDSHAKES_PER_ADDR_PER_SEC"), termsroute.DefaultBudget.PerAddressPerSec); err != nil {
		return nil, err
	}
	if c.Budget.AddressBurst, err = integer("BORG_HANDSHAKE_ADDR_BURST", getenv("BORG_HANDSHAKE_ADDR_BURST"), termsroute.DefaultBudget.AddressBurst, 1); err != nil {
		return nil, err
	}
	c.Response = termsroute.DefaultResponseBudget
	if c.Response.PerSec, err = rate("BORG_RESPONSES_PER_SEC", getenv("BORG_RESPONSES_PER_SEC"), termsroute.DefaultResponseBudget.PerSec); err != nil {
		return nil, err
	}
	if c.Response.Burst, err = integer("BORG_RESPONSE_BURST", getenv("BORG_RESPONSE_BURST"), termsroute.DefaultResponseBudget.Burst, 1); err != nil {
		return nil, err
	}
	if c.Accept, err = termsroute.ParseAcceptConfig("BORG", getenv); err != nil {
		return nil, err
	}
	if listen := strings.TrimSpace(getenv("BORG_LISTEN")); listen != "" {
		h, p, err := net.SplitHostPort(listen)
		port, perr := strconv.Atoi(p)
		if err != nil || h == "" || perr != nil || !digits.MatchString(p) || port < 1 || port > 65535 {
			return nil, fmt.Errorf("BORG_LISTEN: %q is not host:port", listen)
		}
		c.Listen = listen
	}
	if k := strings.TrimSpace(getenv("BORG_PAYEE_KEY")); k != "" {
		if !payeeRE.MatchString(k) {
			return nil, errors.New("BORG_PAYEE_KEY is not 64 lowercase hex characters")
		}
		b, _ := hex.DecodeString(k)
		c.PayeeKey, _ = ec.PrivateKeyFromBytes(b)
		if c.PayeeKey == nil {
			return nil, errors.New("BORG_PAYEE_KEY is not a private key")
		}
	}
	charged := false
	for _, p := range c.Prices {
		charged = charged || p > 0
	}
	if charged && (c.Listen == "" || c.PayeeKey == nil) {
		return nil, errors.New("BORG_PRICES prices a class: BORG_LISTEN and BORG_PAYEE_KEY are required")
	}
	if len(c.Prices) > 0 && c.Listen == "" {
		return nil, errors.New("BORG_PRICES needs BORG_LISTEN, where the terms document is served")
	}
	return c, nil
}
