// Package borgrec is the byte-level contract of borg, version 2: the
// organization record that rides a mined token, the set fields a token
// commits its carriers through, the four locking scripts, the rules a step
// meets against its parent, the fold, the recovery choice, and the records
// that ride unmined carriers (grant, group record, wrap, policy record, index
// page). docs/spec.md is the normative text; this package generates the
// golden vectors under testdata/vectors.
//
// Every record is canonical CBOR through bcommon's cbor package, so one value
// has one encoding a reader accepts. Every decoder bounds its input before the
// CBOR decoder runs.
//
// Nothing here asks a host or a chain: each function decides from the bytes
// it is given. What needs the chain (the canonical tip, which anchor is
// current) is stated as a pure rule over heights and spends the caller
// supplies.
package borgrec

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/chaintoken"
	"github.com/lightwebinc/bcommon/keyed"
	"github.com/lightwebinc/bcommon/pushdrop"
	"github.com/lightwebinc/bcommon/record"
)

// Registry values (docs/frozen.md); frozen once the first record is
// published to a public host.
const (
	// ProtocolName is the BRC-43 protocol name, security level 1.
	ProtocolName = "borg organisation"
	// KeyOrg locks a token output (the root's key, and each signer's key in
	// the multisignature branch) and signs a token's fields.
	KeyOrg = "org"
	// KeyAnchor locks the anchor output of a root token.
	KeyAnchor = "anchor"
	// KeyRecover locks the recovery anchor output of a root token and signs
	// a recovery token's fields.
	KeyRecover = "recover"
	// KeyCarrier locks every carrier's record output, signs its field, and
	// locks the outputs of the trees that fund carriers, under the issuer.
	KeyCarrier = "carrier"
	// KeyChain locks the outputs of the trees that pay for a chain's first
	// token; the outpoint that token spends is the organization's origin.
	KeyChain = "chain"
	// KeyCustody derives the custody key (CustodyKey).
	KeyCustody = "custody"

	// HallProtocolName is the protocol, at security level 2, a wallet
	// derives a principal's hall suffix under.
	HallProtocolName = "borg principal hall"

	// TopicPrefix and LookupService are the overlay names (BRC-87).
	TopicPrefix   = "tm_borg_"
	LookupService = "ls_borg"

	// GrantTypeString is hashed into the BRC-52 certificate type of a
	// membership grant by the rule of BRC-169 section 4.5.
	GrantTypeString = "borg membership grant v2"

	// IndexInfo is the prefix of the HKDF info an index page's sealing key
	// is derived with.
	IndexInfo = "borg index v2"

	// ReleaseProtocolName is BRC-369 section 5.2's protocol for an epoch-key
	// wrap, at security level 2. It is BRC-369's, adopted, not borg's.
	ReleaseProtocolName = "keyed content release"

	// DomainSymmetric and DomainCommitment are BRC-369 section 2's domain
	// strings, adopted verbatim.
	DomainSymmetric  = keyed.DomainSymmetric
	DomainCommitment = keyed.DomainCommitment

	// PermissionService is the service every signer permission is under.
	PermissionService = "borg"
)

// Tags and magics. The tag prefix "bo" belongs to borg. Tag 0x03 was the
// group token of version 1 and is never assigned again.
var (
	TagPrefix = []byte("bo")
	// TagToken is the first field of a token output.
	TagToken = []byte{'b', 'o', 0x01}
	// TagFunding is the one field of a funding-tree output.
	TagFunding = []byte{'b', 'o', 0x02}
	// TagAnchor is the one field of an anchor output.
	TagAnchor = []byte{'b', 'o', 0x04}
	// TagRecovery is the one field of a recovery anchor output.
	TagRecovery = []byte{'b', 'o', 0x05}

	MagicOrg    = []byte{'b', 'o', 'o', 0x02}
	MagicGrant  = []byte{'b', 'o', 'm', 0x02}
	MagicGroup  = []byte{'b', 'o', 'g', 0x02}
	MagicPolicy = []byte{'b', 'o', 'p', 0x02}
	MagicWrap   = []byte{'b', 'o', 'w', 0x02}
	MagicPage   = []byte{'b', 'o', 'i', 0x02}
)

// Derivations under [1, "borg organisation"], each with counterparty anyone,
// so a reader derives the key from the identity key alone.
var (
	Protocol          = wallet.Protocol{SecurityLevel: wallet.SecurityLevelEveryApp, Protocol: ProtocolName}
	OrgDerivation     = pushdrop.Derivation{Protocol: Protocol, KeyID: KeyOrg}
	AnchorDerivation  = pushdrop.Derivation{Protocol: Protocol, KeyID: KeyAnchor}
	RecoverDerivation = pushdrop.Derivation{Protocol: Protocol, KeyID: KeyRecover}
	CarrierDerivation = pushdrop.Derivation{Protocol: Protocol, KeyID: KeyCarrier}
	ChainDerivation   = pushdrop.Derivation{Protocol: Protocol, KeyID: KeyChain}

	// HallProtocol is [2, "borg principal hall"].
	HallProtocol = wallet.Protocol{SecurityLevel: wallet.SecurityLevelEveryAppAndCounterparty, Protocol: HallProtocolName}
	// ReleaseProtocol is BRC-369 section 5.2's derivation protocol.
	ReleaseProtocol = wallet.Protocol{SecurityLevel: wallet.SecurityLevelEveryAppAndCounterparty, Protocol: ReleaseProtocolName}
)

// GrantType is the BRC-52 certificate type of a membership grant:
// SHA-256 of GrantTypeString.
func GrantType() [32]byte { return sha256.Sum256([]byte(GrantTypeString)) }

// GrantTypeBase64 is GrantType as BRC-52 writes a type: standard base64.
func GrantTypeBase64() string {
	t := GrantType()
	return base64.StdEncoding.EncodeToString(t[:])
}

// Bounds (docs/limits.md). A reader accepts every record within them.
const (
	// MaxSafe is 2^53 - 1.
	MaxSafe = 1<<53 - 1
	// MaxTime is 9999-12-31T23:59:59Z, the last second RFC 3339 can write.
	MaxTime = 253402300799
	// MaxEpoch is the largest epoch: BRC-369 writes the epoch as four bytes.
	MaxEpoch = 1<<32 - 1
	// SuffixLen is the length of a hall's suffix.
	SuffixLen = 10
	// MaxHall is the longest hall identifier.
	MaxHall = 50 - len(TopicPrefix)
	// MaxHallName is the longest readable part of a hall identifier.
	MaxHallName = MaxHall - 1 - SuffixLen
	// MinHall is the shortest hall identifier.
	MinHall = 1 + 1 + SuffixLen
	// GroupIDLen is the length of a group identifier.
	GroupIDLen = 16
	// OriginLen is the length of an origin: a txid and an output index as
	// four bytes.
	OriginLen = 36
	// MaxName bounds a display name, in bytes.
	MaxName = 64
	// MaxDelta bounds each change list of one token or group record.
	MaxDelta = 64
	// MaxSet bounds the entries of the roll, the policy set and the group
	// records; MaxIndex the index pages.
	MaxSet   = 65536
	MaxIndex = 4096
	// MaxSigners bounds the signers of an organization, and
	// MaxSignerPermissions the permissions of each, each of at most
	// MaxSignerPermission bytes.
	MaxSigners           = 8
	MaxSignerPermissions = 8
	MaxSignerPermission  = 80
	// ByRoot and ByRecovery are the values of `by` that name the root and
	// the recovery key; 1 to MaxSigners name signer positions.
	ByRoot     = 0
	ByRecovery = 255
	// MaxMembers bounds the members of one group.
	MaxMembers = 1024
	// MaxWraps bounds the wrap carriers one group record names.
	MaxWraps = 64
	// MaxEntries bounds the wraps one wrap record carries.
	MaxEntries = 16
	// MaxOrgRecord bounds an encoded organization record, and
	// MaxCarrierRecord every encoded carrier record.
	MaxOrgRecord     = 16384
	MaxCarrierRecord = 8192
	// MaxKeys bounds the entries of a record map, unknown keys included.
	MaxKeys = 64
	// MaxKind2 is how many current bindings to other organizations a role
	// may have before every one of them gives nothing.
	MaxKind2 = 8
	// RecoveryWindow is how many blocks a root token stays open to a
	// recovery from the root token before it.
	RecoveryWindow = 1008
	// FreshBlocks is how far behind the reader's header tip the block of an
	// "unspent" answer may be, and RecoveryConfirmations how deep a recovery
	// token that could win must be before a reader acts on it.
	FreshBlocks           = 3
	RecoveryConfirmations = 6
	// MaxUncommitted is how many carriers no token has committed a host
	// keeps per funding outpoint.
	MaxUncommitted = 8
	// ExpirySkew is the clock skew a reader allows an expiry.
	ExpirySkew = 300 * time.Second
	// MaxRole and MaxScope bound a role name and a grant's scope, in bytes.
	MaxRole  = 64
	MaxScope = 512
	// WrapLen is the exact length of one wrap: the BRC-78 serialization of a
	// 32-byte scalar.
	WrapLen = 182
	// KeyringEntryLen is the exact length of one master-keyring entry.
	KeyringEntryLen = 80
	// RevealLen is the length of one revealed field revelation key.
	RevealLen = 32
)

// GrantFieldNames are the BRC-52 field names of a membership grant, in the
// order BRC-52 serializes them (sorted). A grant carries no role.
var GrantFieldNames = []string{"expiry", "scope"}

// The refusals. A host counts them by Reason.
var (
	ErrTooLarge   = record.ErrTooLarge
	ErrCBOR       = record.ErrCBOR
	ErrKeyType    = record.ErrKeyType
	ErrMagic      = record.ErrMagic
	ErrMissing    = record.ErrMissing
	ErrType       = record.ErrType
	ErrRange      = record.ErrRange
	ErrList       = record.ErrList
	ErrSignature  = chaintoken.ErrSignature
	ErrIdentity   = errors.New("borgrec: key is not a canonical compressed key, or is one the field refuses")
	ErrHall       = errors.New("borgrec: hall identifier breaks the grammar")
	ErrName       = errors.New("borgrec: name is not 1 to 64 bytes of text")
	ErrChain      = errors.New("borgrec: seq, prev, base and origin disagree")
	ErrSigners    = errors.New("borgrec: signers, quorum and by disagree")
	ErrSet        = errors.New("borgrec: set field is not [count, root, add, remove] within its bounds")
	ErrQualifier  = errors.New("borgrec: entry's qualifier is not its set's")
	ErrStep       = errors.New("borgrec: step does not follow its parent")
	ErrAuthority  = errors.New("borgrec: a signing signer does not hold the permission the change needs")
	ErrLock       = errors.New("borgrec: output script is not the one its record gives")
	ErrFieldSig   = errors.New("borgrec: field signature is not strict or does not verify")
	ErrUnlock     = errors.New("borgrec: input does not carry the signatures by names, each with sighash 0x41")
	ErrShape      = errors.New("borgrec: transaction has the wrong shape")
	ErrMembers    = errors.New("borgrec: member list names a key the group refuses")
	ErrFields     = errors.New("borgrec: grant fields, keyring or reveal are not exactly expiry and scope")
	ErrEntry      = errors.New("borgrec: wrap entry does not match the record")
	ErrRevocation = errors.New("borgrec: revocation outpoint is not the carrier's funding outpoint")
	ErrCert       = errors.New("borgrec: grant certificate signature does not verify")
	ErrReveal     = errors.New("borgrec: revealed field does not decrypt to a valid value")
	ErrRotation   = errors.New("borgrec: group record removes a member without a new epoch, or begins one with the old commitment")
	ErrCount      = errors.New("borgrec: count disagrees with the change lists")
	ErrScope      = errors.New("borgrec: scope breaks the grammar")
	ErrExpiry     = errors.New("borgrec: expiry is not YYYY-MM-DDTHH:MM:SSZ")
	ErrRole       = errors.New("borgrec: role is not 1 to 64 bytes of text")
	ErrRoleName   = errors.New("borgrec: role name breaks the grammar")
	ErrPermission = errors.New("borgrec: permission breaks the grammar")
	ErrBinding    = errors.New("borgrec: policy record's kind and fields disagree")
	ErrPage       = errors.New("borgrec: index page is not sealed as the contract says")
	ErrMineable   = errors.New("borgrec: carrier could be mined")
	ErrFunding    = errors.New("borgrec: carrier does not spend a funding output of its issuer")
	ErrLine       = errors.New("borgrec: group records do not form one line")
)

// Reason is the fixed label a host counts a refusal by.
func Reason(err error) string {
	for _, e := range []struct {
		err error
		s   string
	}{
		{ErrTooLarge, "too-large"}, {ErrCBOR, "cbor"}, {ErrKeyType, "key-type"},
		{ErrMagic, "magic"}, {ErrMissing, "missing"}, {ErrType, "type"},
		{ErrRange, "range"}, {ErrIdentity, "identity"}, {ErrHall, "hall"},
		{ErrName, "name"}, {ErrList, "list"}, {ErrChain, "chain"},
		{ErrSigners, "signers"}, {ErrSet, "set"}, {ErrQualifier, "qualifier"},
		{ErrStep, "step"}, {ErrAuthority, "authority"}, {ErrLock, "lock"},
		{ErrFieldSig, "signature"}, {ErrSignature, "signature-form"}, {ErrUnlock, "unlock"},
		{ErrShape, "shape"}, {ErrMembers, "members"}, {ErrFields, "fields"},
		{ErrEntry, "entry"}, {ErrRevocation, "grant-revocation"}, {ErrCert, "grant-signature"},
		{ErrReveal, "grant-reveal"}, {ErrRotation, "rotation"}, {ErrCount, "count"},
		{ErrScope, "scope"}, {ErrExpiry, "expiry"}, {ErrRole, "role"},
		{ErrRoleName, "role"}, {ErrPermission, "permission"}, {ErrBinding, "binding"},
		{ErrPage, "page"}, {ErrReceipt, "receipt"},
		{ErrMineable, "mineable"}, {ErrFunding, "funding"}, {ErrLine, "group-line"},
	} {
		if errors.Is(err, e.err) {
			return e.s
		}
	}
	return "other"
}
