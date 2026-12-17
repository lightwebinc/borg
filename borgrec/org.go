package borgrec

import (
	"bytes"
	"fmt"

	"github.com/lightwebinc/bcommon/cbor"
	"github.com/lightwebinc/bcommon/record"
)

// Organization record keys.
const (
	OKMagic    = 0
	OKHall     = 1
	OKOrg      = 2
	OKSeq      = 3
	OKPrev     = 4
	OKBase     = 5
	OKName     = 6
	OKOpaque   = 7
	OKCreated  = 8
	OKSigners  = 9
	OKQuorum   = 10
	OKBy       = 11
	OKRecovery = 12
	OKRoll     = 13
	OKPolicy   = 14
	OKGroups   = 15
	OKIndex    = 16
	OKOrigin   = 17
	okLast     = OKOrigin
)

// Signer is one signer of an organization: its key and the borg/
// permissions the root gave it.
type Signer struct {
	Key         []byte
	Permissions []string
}

// Org is one organization record: the second field of a token.
type Org struct {
	Hall     string          // key 1
	Org      []byte          // key 2, the root key
	Seq      uint64          // key 3
	Prev     [32]byte        // key 4, the parent token's txid; zero at seq 0
	Base     [32]byte        // key 5, the token whose state the lists apply to; zero at seq 0
	Name     string          // key 6
	Opaque   bool            // key 7
	Created  uint64          // key 8, Unix seconds, a claim
	Signers  []Signer        // key 9, ascending by key
	Quorum   uint64          // key 10
	By       []uint64        // key 11, who signed
	Recovery []byte          // key 12, the recovery key; nil is CBOR null
	Sets     [4]SetField     // keys 13 to 16: roll, policy, groups, index
	Origin   [OriginLen]byte // key 17, the outpoint the seq 0 token's first input spends
	// Extra holds integer keys above 17, preserved verbatim and ignored.
	Extra cbor.Map
}

// IsRoot reports a root token: one signed by the root ([0]) or by the
// recovery key ([255]). Every other token is a step.
func (o *Org) IsRoot() bool {
	return len(o.By) == 1 && (o.By[0] == ByRoot || o.By[0] == ByRecovery)
}

// IsRecovery reports a recovery token.
func (o *Org) IsRecovery() bool { return len(o.By) == 1 && o.By[0] == ByRecovery }

// SignerKeys is the signers' keys in record order.
func (o *Org) SignerKeys() [][]byte {
	out := make([][]byte, len(o.Signers))
	for i, s := range o.Signers {
		out[i] = s.Key
	}
	return out
}

// CheckSignerPermission holds one signer permission to the grammar, to the
// service borg and to 80 bytes.
func CheckSignerPermission(s string) (Permission, error) {
	if len(s) > MaxSignerPermission {
		return Permission{}, fmt.Errorf("%w: a signer permission over %d bytes", ErrPermission, MaxSignerPermission)
	}
	p, err := ParsePermission(s)
	if err != nil {
		return Permission{}, err
	}
	if p.Service != PermissionService {
		return Permission{}, fmt.Errorf("%w: a signer permission outside the service %s", ErrPermission, PermissionService)
	}
	return p, nil
}

func checkSigners(a []Signer) error {
	if len(a) > MaxSigners {
		return fmt.Errorf("%w: more than %d signers", ErrSigners, MaxSigners)
	}
	for i, s := range a {
		if err := checkOrgKey(s.Key); err != nil {
			return err
		}
		if i > 0 && bytes.Compare(a[i-1].Key, s.Key) >= 0 {
			return fmt.Errorf("%w: signers are not ascending by key", ErrSigners)
		}
		if len(s.Permissions) > MaxSignerPermissions {
			return fmt.Errorf("%w: more than %d permissions for one signer", ErrSigners, MaxSignerPermissions)
		}
		for j, p := range s.Permissions {
			if _, err := CheckSignerPermission(p); err != nil {
				return err
			}
			if j > 0 && s.Permissions[j-1] >= p {
				return fmt.Errorf("%w: a signer's permissions are not ascending", ErrSigners)
			}
		}
	}
	return nil
}

func checkBy(by []uint64) error {
	switch {
	case len(by) == 1 && (by[0] == ByRoot || by[0] == ByRecovery):
		return nil
	case len(by) == 0 || len(by) > MaxSigners:
		return fmt.Errorf("%w: by", ErrSigners)
	}
	for i, p := range by {
		if p < 1 || p > MaxSigners || (i > 0 && by[i-1] >= p) {
			return fmt.Errorf("%w: by", ErrSigners)
		}
	}
	return nil
}

// Validate applies every rule that needs only the record itself, in the
// refusal order of the spec.
func (o *Org) Validate() error {
	if err := record.CheckExtra(o.Extra, okLast, okLast+1); err != nil {
		return err
	}
	if err := CheckHall(o.Hall); err != nil {
		return err
	}
	if err := checkOrgKey(o.Org); err != nil {
		return err
	}
	if err := record.InRange(o.Seq, 0, MaxSafe, "seq"); err != nil {
		return err
	}
	if err := checkName(o.Name); err != nil {
		return err
	}
	if err := record.InRange(o.Created, 1, MaxTime, "created"); err != nil {
		return err
	}
	if err := checkSigners(o.Signers); err != nil {
		return err
	}
	if err := checkBy(o.By); err != nil {
		return err
	}
	if len(o.Recovery) != 0 {
		if err := checkOrgKey(o.Recovery); err != nil {
			return err
		}
	}
	for k := SetRoll; k <= SetIndex; k++ {
		if err := o.Sets[k].Validate(k); err != nil {
			return err
		}
	}
	return o.cross()
}

// cross is the rules across fields.
func (o *Org) cross() error {
	n := uint64(len(o.Signers))
	if (n == 0 && o.Quorum != 0) || (n > 0 && (o.Quorum < 1 || o.Quorum > n)) {
		return fmt.Errorf("%w: quorum is 0 with no signers, else 1 to their number", ErrSigners)
	}
	custody, err := CustodyKey(o.Org)
	if err != nil {
		return err
	}
	if bytes.Equal(o.Recovery, o.Org) || bytes.Equal(o.Recovery, custody) {
		return fmt.Errorf("%w: the recovery key is the root key or its custody key", ErrIdentity)
	}
	for _, s := range o.Signers {
		if bytes.Equal(s.Key, o.Org) || bytes.Equal(s.Key, o.Recovery) || bytes.Equal(s.Key, custody) {
			return fmt.Errorf("%w: a signer is the root, the recovery key or the custody key", ErrSigners)
		}
	}
	if (o.Seq == 0) != zero32(o.Prev[:]) {
		return fmt.Errorf("%w: prev is zero exactly at seq 0", ErrChain)
	}
	if (o.Seq == 0) != zero32(o.Base[:]) {
		return fmt.Errorf("%w: base is zero exactly at seq 0", ErrChain)
	}
	if o.Seq == 0 {
		if len(o.By) != 1 || o.By[0] != ByRoot {
			return fmt.Errorf("%w: the first token is the root's", ErrSigners)
		}
		for k := SetRoll; k <= SetIndex; k++ {
			s := &o.Sets[k]
			if len(s.Remove) != 0 || s.Count != uint64(len(s.Add)) {
				return fmt.Errorf("%w: the first token's %s is its add list", ErrCount, k)
			}
			if s.Root != SetRoot(s.Add) {
				return fmt.Errorf("%w: the first token's %s root is not the root of its add list", ErrSet, k)
			}
		}
	}
	if !o.IsRoot() && o.Base != o.Prev {
		return fmt.Errorf("%w: a step's base is its prev", ErrChain)
	}
	return nil
}

func (o *Org) signerValues() []cbor.Value {
	out := make([]cbor.Value, len(o.Signers))
	for i, s := range o.Signers {
		perms := make([]cbor.Value, len(s.Permissions))
		for j, p := range s.Permissions {
			perms[j] = p
		}
		out[i] = []cbor.Value{append([]byte(nil), s.Key...), perms}
	}
	return out
}

// Encode writes the organization record in canonical CBOR.
func (o *Org) Encode() ([]byte, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	by := make([]cbor.Value, len(o.By))
	for i, p := range o.By {
		by[i] = p
	}
	m := cbor.Map{
		{Key: uint64(OKMagic), Val: MagicOrg},
		{Key: uint64(OKHall), Val: o.Hall},
		{Key: uint64(OKOrg), Val: o.Org},
		{Key: uint64(OKSeq), Val: o.Seq},
		{Key: uint64(OKPrev), Val: append([]byte(nil), o.Prev[:]...)},
		{Key: uint64(OKBase), Val: append([]byte(nil), o.Base[:]...)},
		{Key: uint64(OKName), Val: o.Name},
		{Key: uint64(OKOpaque), Val: o.Opaque},
		{Key: uint64(OKCreated), Val: o.Created},
		{Key: uint64(OKSigners), Val: o.signerValues()},
		{Key: uint64(OKQuorum), Val: o.Quorum},
		{Key: uint64(OKBy), Val: by},
		{Key: uint64(OKRecovery), Val: nullableBytes(o.Recovery)},
		{Key: uint64(OKRoll), Val: o.Sets[SetRoll].value()},
		{Key: uint64(OKPolicy), Val: o.Sets[SetPolicy].value()},
		{Key: uint64(OKGroups), Val: o.Sets[SetGroups].value()},
		{Key: uint64(OKIndex), Val: o.Sets[SetIndex].value()},
		{Key: uint64(OKOrigin), Val: append([]byte(nil), o.Origin[:]...)},
	}
	return record.Encode(m, o.Extra, MaxOrgRecord)
}

func (f *fields) signers(k uint64) ([]Signer, error) {
	a, err := f.Array(k, MaxSigners)
	if err != nil {
		return nil, fmt.Errorf("%w: key %d", ErrSigners, k)
	}
	out := make([]Signer, len(a))
	for i, x := range a {
		p, ok := x.([]cbor.Value)
		if !ok || len(p) != 2 {
			return nil, fmt.Errorf("%w: a signer is [key, permissions]", ErrSigners)
		}
		key, ok1 := p[0].([]byte)
		perms, ok2 := p[1].([]cbor.Value)
		if !ok1 || !ok2 || len(perms) > MaxSignerPermissions {
			return nil, fmt.Errorf("%w: a signer is [key, permissions]", ErrSigners)
		}
		out[i].Key = key
		out[i].Permissions = make([]string, len(perms))
		for j, v := range perms {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("%w: a signer permission is text", ErrSigners)
			}
			out[i].Permissions[j] = s
		}
	}
	return out, checkSigners(out)
}

// DecodeOrg parses an organization record in the refusal order.
func DecodeOrg(p []byte) (*Org, error) {
	f, err := decodeRecord(p, MaxOrgRecord, okLast, MagicOrg)
	if err != nil {
		return nil, err
	}
	o := &Org{Extra: f.Extra}
	if o.Hall, err = f.Text(OKHall); err != nil {
		return nil, err
	}
	if err := CheckHall(o.Hall); err != nil {
		return nil, err
	}
	if o.Org, err = f.BytesN(OKOrg, -1); err != nil {
		return nil, err
	}
	if err := checkOrgKey(o.Org); err != nil {
		return nil, err
	}
	if o.Seq, err = f.Uint(OKSeq, 0, MaxSafe); err != nil {
		return nil, err
	}
	b, err := f.BytesN(OKPrev, 32)
	if err != nil {
		return nil, err
	}
	copy(o.Prev[:], b)
	if b, err = f.BytesN(OKBase, 32); err != nil {
		return nil, err
	}
	copy(o.Base[:], b)
	if o.Name, err = f.Text(OKName); err != nil {
		return nil, err
	}
	if err := checkName(o.Name); err != nil {
		return nil, err
	}
	if o.Opaque, err = f.Bool(OKOpaque); err != nil {
		return nil, err
	}
	if o.Created, err = f.Uint(OKCreated, 1, MaxTime); err != nil {
		return nil, err
	}
	if o.Signers, err = f.signers(OKSigners); err != nil {
		return nil, err
	}
	if o.Quorum, err = f.Uint(OKQuorum, 0, MaxSigners); err != nil {
		return nil, err
	}
	by, err := f.Array(OKBy, MaxSigners)
	if err != nil {
		return nil, fmt.Errorf("%w: by", ErrSigners)
	}
	o.By = make([]uint64, len(by))
	for i, v := range by {
		n, ok := v.(uint64)
		if !ok {
			return nil, fmt.Errorf("%w: by", ErrSigners)
		}
		o.By[i] = n
	}
	if err := checkBy(o.By); err != nil {
		return nil, err
	}
	if o.Recovery, err = f.nullableBytes(OKRecovery); err != nil {
		return nil, err
	}
	if len(o.Recovery) != 0 {
		if err := checkOrgKey(o.Recovery); err != nil {
			return nil, err
		}
	} else if v, _ := f.Get(OKRecovery); v != nil {
		return nil, fmt.Errorf("%w: recovery is a key or null", ErrIdentity)
	}
	for k := SetRoll; k <= SetIndex; k++ {
		v, err := f.Need(uint64(OKRoll + int(k)))
		if err != nil {
			return nil, err
		}
		if o.Sets[k], err = decodeSetField(v, k); err != nil {
			return nil, err
		}
	}
	if b, err = f.BytesN(OKOrigin, OriginLen); err != nil {
		return nil, err
	}
	copy(o.Origin[:], b)
	if err := o.cross(); err != nil {
		return nil, err
	}
	return o, nil
}
