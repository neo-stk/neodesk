package ws

// Query is the search of the request target without its "?", as
// new URL(req.url).search held it: percent-encoded as the URL Standard
// leaves it, the fragment cut off. "" when there is none or it is empty.
func (u *Upgrade) Query() string { return u.query }
