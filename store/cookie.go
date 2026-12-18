package store

// Cookie is one browser cookie of a stored session, in the shape the HTTP
// client needs to send it again.
type Cookie struct {
	Issuer   string `json:"issuer,omitempty"` // trusted origin, E20-T4
	Name     string `json:"name"`
	Value    string `json:"value"`
	Domain   string `json:"domain"`    // host the cookie belongs to, lower case, no leading dot
	HostOnly bool   `json:"host_only"` // true: sent only to exactly Domain
	Path     string `json:"path"`
	Secure   bool   `json:"secure"`
	HTTPOnly bool   `json:"http_only"`
	Expires  int64  `json:"expires"` // Unix seconds; 0 means session cookie
}
