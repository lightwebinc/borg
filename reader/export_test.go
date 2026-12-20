package reader

// DropPath forgets the tokens a read verified, as a read whose path lacks
// the seq 0 token would hold them.
func DropPath(o *Org) { o.path = nil }
