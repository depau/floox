package web

import (
	"net/http"
	"sync"
	"time"
)

// tzCookie carries the browser's IANA time zone; the layout's script keeps
// it set, so every rendered page (including the sign-in and tablet Store
// pages) reports the visitor's zone on the next request.
const tzCookie = "floox_tz"

// locations caches time zones loaded from the floox_tz cookie.
var locations sync.Map // string -> *time.Location

// Location returns the visitor's time zone from the floox_tz cookie, or the
// server's local zone when the cookie is missing, invalid or oversized.
func Location(r *http.Request) *time.Location {
	name := ""
	if c, err := r.Cookie(tzCookie); err == nil {
		name = c.Value
	}
	if name == "" || len(name) > 64 {
		return time.Local
	}
	if cached, ok := locations.Load(name); ok {
		return cached.(*time.Location)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.Local
	}
	locations.Store(name, loc)
	return loc
}
