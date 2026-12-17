package borgrec

// The recovery choice and the rules about spend answers are pure rules over
// mined heights. They are reader and index rules: no host admits or refuses
// a token by them.

// Winner is which of a root token P's two anchors the spine follows.
type Winner int

// The outcomes of Choose.
const (
	// WinNone: neither anchor is spent by a token; the spine ends at P.
	WinNone Winner = iota
	// WinRoot: the spine goes to N, the root token that spends P's ordinary
	// anchor; a recovery token on P's recovery anchor is void.
	WinRoot
	// WinRecovery: the spine goes to X, the recovery token that spends P's
	// recovery anchor; N and everything after it are void.
	WinRecovery
)

// Choose is the choice rule. hasN and nHeight are the root token N that
// spends P's ordinary anchor and the height it was mined at; hasX and
// xHeight the recovery token X that spends P's recovery anchor. With both,
// the spine goes to X when N was mined fewer than 1,008 blocks before X, or
// after it; otherwise to N. Heights come from the tokens' own Merkle proofs.
func Choose(hasN bool, nHeight uint32, hasX bool, xHeight uint32) Winner {
	switch {
	case !hasN && !hasX:
		return WinNone
	case !hasX:
		return WinRoot
	case !hasN:
		return WinRecovery
	}
	if int64(xHeight)-int64(nHeight) < RecoveryWindow {
		return WinRecovery
	}
	return WinRoot
}

// Final reports whether "P's recovery anchor is unspent", read as of a block
// at height asOf, is final for a P whose successor N was mined at nHeight:
// only from 1,008 blocks above the successor. An answer read earlier is
// asked again, because a recovery token mined later could still win.
func Final(nHeight, asOf uint32) bool {
	return int64(asOf)-int64(nHeight) >= RecoveryWindow
}

// Settled reports whether a reader may act on the choice between N and X
// when the reader's header tip is at tip. A recovery token that plainly
// loses is ignored at once. One that would win, or that lies within 6
// blocks of the 1,008 boundary on the losing side, is acted on only once it
// is 6 blocks deep, so a short reorganization cannot flip the organization
// under a verdict; until then the reader is unverified.
func Settled(hasN bool, nHeight uint32, xHeight, tip uint32) bool {
	deep := int64(tip)-int64(xHeight)+1 >= RecoveryConfirmations
	if !hasN {
		return deep
	}
	d := int64(xHeight) - int64(nHeight)
	if d < RecoveryWindow+RecoveryConfirmations {
		return deep
	}
	return true
}

// Fresh reports whether an "unspent" answer as of a block at height asOf,
// which the reader has found on its own header chain, is fresh enough for a
// reader whose header tip is at tip: at most 3 blocks behind.
func Fresh(asOf, tip uint32) bool {
	return asOf <= tip && tip-asOf <= FreshBlocks
}
